// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// Only a worker that still sends heartbeats, can run the DAG, and is not in
// removal counts, however the clock of the coordinator that records the
// heartbeats differs.
func TestWorkersCheck(t *testing.T) {
	t.Parallel()
	const certificateID = "certificate-1"
	gpu := map[string]string{"gpu": "true"}
	chat := []string{spec.ConnectionConsumerChat}
	for _, tc := range []struct {
		name           string
		record         dispatch.WorkerHeartbeatRecord
		skew           time.Duration
		stoppedFor     time.Duration
		otherNamespace bool
		inRemoval      bool
		up             bool
	}{
		{name: "Up", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, up: true},
		{name: "CoordinatorClockBehind", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, skew: -time.Hour, up: true},
		{name: "CoordinatorClockAhead", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, skew: time.Hour, up: true},
		{name: "Stopped", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, stoppedFor: 10 * time.Second},
		{name: "InRemoval", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, inRemoval: true},
		{name: "OtherLabels", record: dispatch.WorkerHeartbeatRecord{ConnectionConsumers: chat}},
		{name: "NoChatSteps", record: dispatch.WorkerHeartbeatRecord{Labels: gpu}},
		{name: "NoNamespaces", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, otherNamespace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				heartbeats := heartbeatsFunc(func() dispatch.WorkerHeartbeatRecord {
					// A worker sends a heartbeat every second.
					last := time.Now().Truncate(time.Second)
					if tc.stoppedFor > 0 {
						last = start.Add(-tc.stoppedFor)
					}
					record := tc.record
					record.WorkerID, record.CertificateID = "worker-1", certificateID
					record.LastHeartbeatAt = last.Add(tc.skew).UnixMilli()
					return record
				})
				certificates, err := store.NewWorkerCertificateStore(file.NewCollection(t.TempDir()))
				require.NoError(t, err)
				require.NoError(t, certificates.Create(t.Context(), persis.WorkerCertificate{ID: certificateID, State: persis.WorkerCertificateActive}))
				if tc.inRemoval {
					_, err := certificates.MarkRemoving(t.Context(), certificateID, "worker-1", time.Now, false)
					require.NoError(t, err)
				}
				workers := &queue.Workers{Heartbeats: heartbeats, Certificates: certificates, OtherNamespace: tc.otherNamespace}
				dag := &ir.DAG{Name: "child", WorkerSelector: gpu, Steps: []ir.Step{{Name: "plan", Chat: true}}}

				err = workers.Check(t.Context(), workers.Need(dag, nil))

				if tc.up {
					require.NoError(t, err)
				} else {
					_, missing := errors.AsType[*queue.NoWorkerError](err)
					require.True(t, missing, "%v", err)
				}
				assert.Less(t, time.Since(start), 10*time.Second)
			})
		})
	}
}

// A run of another namespace whose matching workers all lack namespaces waits
// under a condition that says so and what to upgrade, rather than one that
// says no worker matches.
func TestNamespaceRunNeedsNamespaceWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	dag := &ir.DAG{Name: "forecast", WorkerSelector: map[string]string{"gpu": "true"}}
	older := dispatch.WorkerHeartbeatRecord{
		WorkerID: "gpu-1", Labels: map[string]string{"gpu": "true"}, LastHeartbeatAt: now.UnixMilli(),
	}
	shortfall := func(otherNamespace bool) queue.WorkerShortfall {
		return queue.NewWorkerNeed(dag, nil, "", otherNamespace).Shortfall([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute)
	}

	assert.Equal(t, queue.NoNamespaceWorker, shortfall(true))
	conditions := queue.NoNamespaceWorker.Conditions(dag.WorkerSelector, now)
	assert.Contains(t, conditions[0].Message, "Upgrade the matching workers.")
	assert.Equal(t, queue.NoShortfall, shortfall(false), "a default-namespace run takes the older worker")

	older.Namespaces = true
	assert.Equal(t, queue.NoShortfall, shortfall(true))
}

// A coordinator of either release refuses another namespace's run that no
// matching worker can take, and the run waits under the condition that says
// so.
func TestRefusedShortfallOfNamespaceRefusal(t *testing.T) {
	t.Parallel()

	for _, refusal := range []string{
		"no workers match the required selector: the run belongs to another namespace than the default one, and no matching worker supports namespaces",
		"no workers match the required selector: the run belongs to another namespace than the default one, and no matching worker has namespaces on",
		"no workers match the required selector: the run belongs to another project than the default one, and no matching worker has projects on",
	} {
		assert.Equal(t, queue.NoNamespaceWorker, queue.RefusedShortfall(errors.New(refusal)), refusal)
	}
}

// A run with a held step needs a worker that keeps it from starting. A stored
// status can have empty entries among its nodes.
func TestHeldRunNeedsHoldWorker(t *testing.T) {
	t.Parallel()

	held := &ir.DAGRunStatus{Nodes: []*ir.Node{nil, {Status: ir.NodeOnHold, Hold: &ir.StepHold{By: "alice"}}}}
	assert.Equal(t, []string{spec.ConnectionConsumerHold}, queue.NewWorkerNeed(&ir.DAG{}, held, "", false).Consumers)
	free := &ir.DAGRunStatus{Nodes: []*ir.Node{nil, {}}}
	assert.Empty(t, queue.NewWorkerNeed(&ir.DAG{}, free, "", false).Consumers)
}

// A queued run names one thing that its matching workers lack, and connections
// only when a consumer that needs one is missing.
func TestShortfallNamesWhatWorkersLack(t *testing.T) {
	t.Parallel()

	const (
		connections = spec.ConnectionConsumerMCP
		identity    = connection.ConsumerIdentity
		agentRun    = spec.ConnectionConsumerAgentRun
		chat        = spec.ConnectionConsumerChat
		sandbox     = spec.ConnectionConsumerSandbox
	)
	type consumers = []string
	now := time.Now()
	for name, tc := range map[string]struct {
		needs   consumers
		workers []consumers
		want    queue.WorkerShortfall
	}{
		"Connections": {consumers{connections}, []consumers{nil}, queue.NoConnectionWorker},
		"Identity":    {consumers{identity}, []consumers{nil}, queue.NoIdentityWorker},
		"AgentRun":    {consumers{agentRun, agentRun + ".codex"}, []consumers{nil}, queue.NoAgentRunWorker},
		"Chat":        {consumers{chat}, []consumers{nil}, queue.NoChatWorker},
		"Sandbox":     {consumers{sandbox}, []consumers{nil}, queue.NoSandboxWorker},
		"Hold":        {consumers{spec.ConnectionConsumerHold}, []consumers{nil}, queue.NoHoldWorker},
		"LiveRetry":   {consumers{spec.ConnectionConsumerLiveRetry}, []consumers{nil}, queue.NoLiveRetryWorker},

		"ConnectionsAndIdentity": {consumers{identity, connections}, []consumers{nil}, queue.NoConnectionWorker},
		"ConnectionsAndAgentRun": {consumers{agentRun, connections}, []consumers{nil}, queue.NoConnectionWorker},
		"ConnectionsAndChat":     {consumers{chat, connections}, []consumers{nil}, queue.NoConnectionWorker},
		"IdentityAndAgentRun":    {consumers{agentRun, identity}, []consumers{nil}, queue.NoIdentityWorker},
		"IdentityAndChat":        {consumers{chat, identity}, []consumers{nil}, queue.NoIdentityWorker},
		"AgentRunAndChat":        {consumers{chat, agentRun}, []consumers{nil}, queue.NoAgentRunWorker},
		"ChatAndSandbox":         {consumers{chat, sandbox}, []consumers{nil}, queue.NoChatWorker},

		"OnlyIdentityOfPair": {consumers{connections, identity}, []consumers{{connections}}, queue.NoIdentityWorker},
		"ClosestWorker":      {consumers{connections, identity, chat}, []consumers{nil, {connections, identity}, {connections, chat}}, queue.NoChatWorker},
		"OneRunsAll":         {consumers{identity, chat}, []consumers{nil, {identity, chat}}, queue.NoShortfall},
		"OnlySandboxLacking": {consumers{chat, sandbox}, []consumers{nil, {chat}}, queue.NoSandboxWorker},
		"OneRunsSandboxes":   {consumers{sandbox}, []consumers{nil, {sandbox}}, queue.NoShortfall},
		"NoNeeds":            {nil, []consumers{nil}, queue.NoShortfall},
	} {
		var records []dispatch.WorkerHeartbeatRecord
		for _, runs := range tc.workers {
			records = append(records, dispatch.WorkerHeartbeatRecord{WorkerID: "worker", LastHeartbeatAt: now.UnixMilli(), ConnectionConsumers: runs})
		}
		assert.Equal(t, tc.want, queue.WorkerNeed{Consumers: tc.needs}.Shortfall(records, now, time.Minute), name)
	}
}

// A coordinator refuses a run with a sandboxed step that no matching worker
// can run, and the run waits under the condition that says how to find what
// the hosts of the workers lack.
func TestRefusedShortfallOfSandboxRefusal(t *testing.T) {
	t.Parallel()

	refusal := errors.New(`no workers match the required selector: no matching worker can run a sandbox; "dagu sandbox check" on the host of a worker tells what it lacks`)
	shortfall := queue.RefusedShortfall(refusal)
	require.Equal(t, queue.NoSandboxWorker, shortfall)
	conditions := shortfall.Conditions(map[string]string{"gpu": "true"}, time.Now())
	require.Len(t, conditions, 2)
	assert.Equal(t, ir.NoSandboxWorkerRunnableMessage, conditions[0].Message)
	assert.Equal(t, ir.NoSandboxWorkerReadyMessage, conditions[1].Message)
	assert.Equal(t, map[string]string{"gpu": "true"}, conditions[1].WorkerSelector)
}

// heartbeatsFunc is a store with the heartbeat of one worker.
type heartbeatsFunc func() dispatch.WorkerHeartbeatRecord

func (f heartbeatsFunc) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	return []dispatch.WorkerHeartbeatRecord{f()}, nil
}

func (heartbeatsFunc) Upsert(context.Context, dispatch.WorkerHeartbeatRecord) error { return nil }

func (heartbeatsFunc) Get(context.Context, string) (*dispatch.WorkerHeartbeatRecord, error) {
	return nil, nil
}

func (heartbeatsFunc) DeleteStale(context.Context, time.Time) (int, error) { return 0, nil }
