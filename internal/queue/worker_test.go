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

				err = workers.Check(t.Context(), workers.Need(dag))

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
		return queue.NewWorkerNeed(dag, "", otherNamespace).Shortfall([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute)
	}

	assert.Equal(t, queue.NoNamespaceWorker, shortfall(true))
	conditions := queue.NoNamespaceWorker.Conditions(dag.WorkerSelector, now)
	assert.Contains(t, conditions[0].Message, "Upgrade the matching workers and turn namespaces on")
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
		"no workers match the required selector: the run belongs to another namespace than the default one, and no matching worker has namespaces on",
		"no workers match the required selector: the run belongs to another project than the default one, and no matching worker has projects on",
	} {
		assert.Equal(t, queue.NoNamespaceWorker, queue.RefusedShortfall(errors.New(refusal)), refusal)
	}
}

// A queued run says that the matching workers must support its identity when
// they lack only that, and that they must support connections when they lack
// those too. The scheduler finds it itself or reads the coordinator's refusal.
func TestIdentityRunNeedsIdentityWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	inline := &ir.DAG{Name: "etl", Identities: []ir.Identity{{Target: &ir.IdentityTarget{Provider: ir.IdentityProviderAWS}}}}
	mixed := &ir.DAG{Name: "etl", Identities: inline.Identities, Steps: []ir.Step{
		{Name: "read", ExecutorConfig: ir.ExecutorConfig{Type: "mcp", Config: map[string]any{"connection": "work"}}},
	}}
	shortfall := func(dag *ir.DAG, consumers ...string) queue.WorkerShortfall {
		return queue.NewWorkerNeed(dag, "", false).Shortfall([]dispatch.WorkerHeartbeatRecord{
			{WorkerID: "worker-1", LastHeartbeatAt: now.UnixMilli(), ConnectionConsumers: consumers},
		}, now, time.Minute)
	}

	assert.Equal(t, queue.NoIdentityWorker, shortfall(inline))
	assert.Equal(t, queue.NoIdentityWorker, shortfall(inline, spec.SupportedConnectionConsumers()...))
	assert.Equal(t, queue.NoIdentityWorker, shortfall(mixed, spec.SupportedConnectionConsumers()...))
	assert.Equal(t, queue.NoConnectionWorker, shortfall(mixed))
	assert.Equal(t, queue.NoShortfall, shortfall(inline, "identity"))

	assert.Equal(t, queue.NoIdentityWorker, queue.RefusedShortfall(errors.New(
		"no workers match the required selector: the DAG uses an identity, which no matching worker supports; upgrade the matching workers")))
	conditions := queue.NoIdentityWorker.Conditions(nil, now)
	assert.Equal(t, "The DAG-run cannot start because its DAG uses an identity, which no healthy matching worker supports. Upgrade the matching workers.", conditions[0].Message)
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
