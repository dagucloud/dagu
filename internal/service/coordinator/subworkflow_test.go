// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSubWorkflowRunnerFactoryDoesNotCleanInjectedDispatcher(t *testing.T) {
	t.Parallel()

	dispatcher := &borrowedDispatcher{}
	factory := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
		Dispatcher:      dispatcher,
		DefaultExecMode: config.ExecutionModeDistributed,
	})
	runner, err := factory(context.Background())
	require.NoError(t, err)

	cleaner, ok := runner.(interface{ Cleanup(context.Context) error })
	require.True(t, ok)
	require.NoError(t, cleaner.Cleanup(context.Background()))
	assert.Zero(t, dispatcher.cleanupCalls)
}

type borrowedDispatcher struct {
	cleanupCalls int
}

func (*borrowedDispatcher) Dispatch(context.Context, dispatch.DispatchRequest) error {
	return nil
}

func (d *borrowedDispatcher) Cleanup(context.Context) error {
	d.cleanupCalls++
	return nil
}

func (*borrowedDispatcher) GetDAGRunStatus(
	context.Context,
	string,
	string,
	*ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	return &dispatch.DAGRunStatusResult{}, nil
}

func (*borrowedDispatcher) RequestCancel(context.Context, string, string, *ir.DAGRunRef) error {
	return nil
}

// A runner of a worker pushes the status of a child run to the coordinator
// and writes none to the local store, so with ConfirmRecord the result of a
// fresh child run names the attempt that the coordinator reads back, and
// none when the coordinator has no status of the run.
func TestSubWorkflowRunnerConfirmsRecordOnWorker(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	root := ir.NewDAGRunRef("worker-parent", uuid.Must(uuid.NewV7()).String())
	run := func(coord *workerCoordinator) (string, *ir.RunStatus) {
		factory := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
			Dispatcher:    coord,
			DAGRunMgr:     th.DAGRunMgr,
			DAGRepository: th.DAGRepository,
			StatusPusher:  coord,
			WorkerID:      "worker-1",
		})
		runner, err := factory(th.Context)
		require.NoError(t, err)
		child := th.DAG(t, "name: worker-tool\nsteps:\n  - name: work\n    run: echo ok\n")
		runID := uuid.Must(uuid.NewV7()).String()
		result, err := runner.Run(th.Context, runtimeexec.SubWorkflowRequest{
			DAG: child.DAG, RootDAGRun: root, ParentDAGRun: root, RunID: runID, ConfirmRecord: true,
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		_, err = th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
		require.Error(t, err, "the worker keeps no local status of the child run")
		return runID, result
	}

	coord := &workerCoordinator{}
	runID, result := run(coord)
	recorded, ok := coord.status(root, runID)
	require.True(t, ok, "the child run pushed its status")
	require.NotEmpty(t, result.AttemptID)
	assert.Equal(t, recorded.AttemptID, result.AttemptID)

	_, result = run(&workerCoordinator{lost: true})
	assert.Empty(t, result.AttemptID, "the coordinator has no status of the run")
}

// workerCoordinator stands in for the coordinator of a worker: it keeps the
// statuses that child runs push, below their root run, and answers the
// status lookup from them. With lost, it keeps none.
type workerCoordinator struct {
	borrowedDispatcher
	lost bool

	mu       sync.Mutex
	statuses map[string]ir.DAGRunStatus
}

func (c *workerCoordinator) Push(_ context.Context, status ir.DAGRunStatus) error {
	if c.lost {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.statuses == nil {
		c.statuses = make(map[string]ir.DAGRunStatus)
	}
	c.statuses[status.Root.ID+"/"+status.DAGRunID] = status
	return nil
}

func (c *workerCoordinator) GetDAGRunStatus(
	_ context.Context,
	_ string,
	dagRunID string,
	rootRef *ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	if rootRef == nil {
		return &dispatch.DAGRunStatusResult{}, nil
	}
	status, ok := c.status(*rootRef, dagRunID)
	if !ok {
		return &dispatch.DAGRunStatusResult{}, nil
	}
	return &dispatch.DAGRunStatusResult{Found: true, Status: &status}, nil
}

func (c *workerCoordinator) status(root ir.DAGRunRef, dagRunID string) (ir.DAGRunStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	status, ok := c.statuses[root.ID+"/"+dagRunID]
	return status, ok
}
