// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// fixedNodes is a namespace of fixed nodes, read by name as the store reads
// them.
type fixedNodes []inventory.ResolvedNode

func (n fixedNodes) Select(context.Context, string) ([]inventory.ResolvedNode, error) {
	return nil, errors.New("not used")
}

func (n fixedNodes) Named(_ context.Context, names []string) ([]inventory.ResolvedNode, error) {
	return inventory.Named(n, names), nil
}

// enqueueBound queues run-1 of a node: required DAG bound to gw-1, recorded
// as started bound to the worker node boundWorker, with a held step if held is set.
func (f *queueFixture) enqueueBound(boundWorker string, held bool) {
	f.t.Helper()
	f.dag.NodeRequired = true
	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	require.NoError(f.t, run.Open(f.ctx))
	st := ir.InitialStatus(f.dag)
	st.Status, st.DAGRunID, st.AttemptID = ir.Queued, "run-1", run.ID()
	st.TargetNodes = []string{"gw-1"}
	st.BoundWorker = boundWorker
	if held {
		st.Nodes[0].Hold = &ir.StepHold{By: "alice"}
	}
	require.NoError(f.t, run.Write(f.ctx, st))
	require.NoError(f.t, run.Close(f.ctx))
	require.NoError(f.t, f.queueStore.Enqueue(f.ctx, f.dag.Name, queuedomain.QueuePriorityHigh, ir.NewDAGRunRef(f.dag.Name, "run-1")))
}

// queuedRunStatus returns the status of run-1.
func (f *queueFixture) queuedRunStatus() *ir.DAGRunStatus {
	f.t.Helper()
	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(f.dag.Name, "run-1"))
	require.NoError(f.t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(f.t, err)
	return status
}

// A queued run bound to a worker node goes to that worker, bound to it, in
// local mode too.
func TestQueueProcessor_DispatchesWorkerBoundRunToItsWorker(t *testing.T) {
	f := newQueueFixture(t).withDAG("deploy-one", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeLocal, "")
	f.processor.dagExecutor.nodes = fixedNodes{{Name: "gw-1", Kind: inventory.NodeKindWorker}}
	f.enqueueBound("gw-1", false)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	require.Equal(t, int32(1), dispatcher.callCount.Load())
	task := dispatcher.lastReq.Task
	assert.Equal(t, "gw-1", task.TargetWorkerID)
	assert.Equal(t, "gw-1", task.BoundNode)
}

// A queued run bound to a worker node fails without a coordinator, rather
// than staying queued or running on the Dagu host.
func TestQueueProcessor_FailsWorkerBoundRunWithoutCoordinator(t *testing.T) {
	f := newQueueFixture(t).withDAG("deploy-one", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)
	f.processor.dagExecutor = NewDAGExecutor(nil, nil, config.ExecutionModeLocal, "")
	f.processor.dagExecutor.nodes = fixedNodes{{Name: "gw-1", Kind: inventory.NodeKindWorker}}
	f.enqueueBound("gw-1", false)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	status := f.queuedRunStatus()
	assert.Equal(t, ir.Failed, status.Status)
	assert.Contains(t, status.Error, intake.ErrNoCoordinator.Error())
	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	assert.Empty(t, items)
}

// A queued run started bound to worker node gw-1 fails once an inventory node
// takes the name, rather than running bound to that SSH node.
func TestQueueProcessor_FailsWorkerBoundRunWhenNodeChanged(t *testing.T) {
	f := newQueueFixture(t).withDAG("deploy-one", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeLocal, "")
	f.processor.dagExecutor.nodes = fixedNodes{{Name: "gw-1", Host: "10.0.0.5"}}
	f.enqueueBound("gw-1", false)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	assert.Zero(t, dispatcher.callCount.Load())
	status := f.queuedRunStatus()
	assert.Equal(t, ir.Failed, status.Status)
	assert.Contains(t, status.Error, `node "gw-1": `+intake.ErrWorkerNodeChanged.Error())
}

// A coordinator refuses a queued run bound to gw-1 because its worker is
// being removed, or does not support something that the run needs. The run
// fails rather than staying queued, as for a worker that is offline.
func TestQueueProcessor_FailsWorkerBoundRunOfUnfitWorker(t *testing.T) {
	for name, refusal := range map[string]string{
		"Removing": `worker node "gw-1" is being removed`,
		"WithoutNamespaces": `worker node "gw-1": no workers match the required selector: the run belongs to another namespace than the default one, ` +
			`and no matching worker has namespaces on: gw-1 (Dagu 2.28.1); upgrade them to Dagu 3.0.0 and turn namespaces on`,
		"WithoutConnections": `worker node "gw-1": no workers match the required selector: the DAG declares connections, which no matching worker supports; upgrade the matching workers`,
		"WithoutIdentities":  `worker node "gw-1": no workers match the required selector: the DAG uses an identity, which no matching worker supports; upgrade the matching workers`,
		"WithoutAgentRun":    `worker node "gw-1": no worker runs agent.run: upgrade the matching workers`,
		"WithoutChat":        `worker node "gw-1": no worker runs chat steps: upgrade the matching workers`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t).withDAG("deploy-one", 1).
				withProcessor(config.Queues{}).
				simulateQueue(1, false)
			refused := status.Error(codes.FailedPrecondition, refusal)
			dispatcher := &mockDispatcher{errFunc: func(int32) error { return refused }}
			f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeLocal, "")
			f.processor.dagExecutor.nodes = fixedNodes{{Name: "gw-1", Kind: inventory.NodeKindWorker}}
			f.enqueueBound("gw-1", false)

			f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

			status := f.queuedRunStatus()
			assert.Equal(t, ir.Failed, status.Status)
			assert.Contains(t, status.Error, refusal)
			items, err := f.queueStore.List(f.ctx, f.dag.Name)
			require.NoError(t, err)
			assert.Empty(t, items)
		})
	}
}

// The run of a worker that is up and lacks support for identities, or for the
// held step of the run, fails. It stays queued when the worker fell silent, by
// its clock or the scheduler's, and when the worker came back with that support
// after the refusal.
func TestQueueProcessor_KeepsWorkerBoundRunWhileWorkerRestarts(t *testing.T) {
	const (
		noIdentity = `worker node "gw-1": no workers match the required selector: the DAG uses an identity, which no matching worker supports; upgrade the matching workers`
		noHold     = `worker node "gw-1": no matching worker can hold steps, and a step of the run is on hold: upgrade the matching workers`
	)
	for name, tc := range map[string]struct {
		refusal      string
		heartbeatAge time.Duration
		consumers    []string
		want         ir.Status
	}{
		"Up":       {noIdentity, 0, nil, ir.Failed},
		"UpHeld":   {noHold, 0, nil, ir.Failed},
		"Silent":   {noIdentity, 10 * time.Second, nil, ir.Queued},
		"Ahead":    {noIdentity, -10 * time.Second, nil, ir.Queued},
		"Upgraded": {noIdentity, 0, []string{connection.ConsumerIdentity}, ir.Queued},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t).withDAG("deploy-one", 1).
				withProcessor(config.Queues{}).
				simulateQueue(1, false)
			held := tc.refusal == noHold
			if !held {
				f.dag.Identities = []ir.Identity{{Connection: "aws"}}
			}
			heartbeats := store.NewWorkerHeartbeatStore(file.NewCollection(filepath.Join(t.TempDir(), "heartbeats")))
			require.NoError(t, heartbeats.Upsert(f.ctx, dispatch.WorkerHeartbeatRecord{
				WorkerID: "gw-1", ConnectionConsumers: tc.consumers,
				LastHeartbeatAt: time.Now().Add(-tc.heartbeatAge).UnixMilli(),
			}))
			WithWorkerHeartbeatStore(heartbeats)(f.processor)
			dispatcher := &mockDispatcher{errFunc: func(int32) error { return status.Error(codes.FailedPrecondition, tc.refusal) }}
			f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeLocal, "")
			f.processor.dagExecutor.nodes = fixedNodes{{Name: "gw-1", Kind: inventory.NodeKindWorker}}
			f.enqueueBound("gw-1", held)

			f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

			require.Equal(t, int32(1), dispatcher.callCount.Load())
			assert.Equal(t, tc.want, f.queuedRunStatus().Status)
		})
	}
}
