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
// and writes none to the local store. With ConfirmRecord, the result of a
// fresh child run names the attempt of the child only when the coordinator
// answers its last push naming that attempt as saved: not when a coordinator
// that predates the answer names none, nor when it names another attempt,
// such as a newer attempt of the same run that took the record.
func TestSubWorkflowRunnerConfirmsRecordOnWorker(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	root := ir.NewDAGRunRef("worker-root", uuid.Must(uuid.NewV7()).String())
	parent := ir.NewDAGRunRef("worker-parent", uuid.Must(uuid.NewV7()).String())
	run := func(answer func(ir.DAGRunStatus) string) (*ir.RunStatus, ir.DAGRunStatus) {
		coord := &workerCoordinator{answer: answer}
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
			DAG: child.DAG, RootDAGRun: root, ParentDAGRun: parent, RunID: runID, ConfirmRecord: true,
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		_, err = th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
		require.Error(t, err, "the worker keeps no local status of the child run")
		last, ok := coord.lastPush()
		require.True(t, ok, "the child run pushed its status")
		require.Equal(t, root, last.Root)
		require.Equal(t, parent, last.Parent)
		return result, last
	}

	result, last := run(func(status ir.DAGRunStatus) string { return status.AttemptID })
	require.NotEmpty(t, result.AttemptID)
	assert.Equal(t, last.AttemptID, result.AttemptID)

	result, _ = run(func(ir.DAGRunStatus) string { return "" })
	assert.Empty(t, result.AttemptID, "an older coordinator names no saved attempt")

	result, _ = run(func(ir.DAGRunStatus) string { return "newer-attempt" })
	assert.Empty(t, result.AttemptID, "the coordinator saved another attempt")
}

// workerCoordinator stands in for the coordinator of a worker: it answers
// each pushed status with the attempt that answer names as saved.
type workerCoordinator struct {
	borrowedDispatcher
	answer func(ir.DAGRunStatus) string

	mu     sync.Mutex
	pushed []ir.DAGRunStatus
}

func (c *workerCoordinator) Push(ctx context.Context, status ir.DAGRunStatus) error {
	_, err := c.PushAcknowledged(ctx, status)
	return err
}

func (c *workerCoordinator) PushAcknowledged(_ context.Context, status ir.DAGRunStatus) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pushed = append(c.pushed, status)
	return c.answer(status), nil
}

func (c *workerCoordinator) lastPush() (ir.DAGRunStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pushed) == 0 {
		return ir.DAGRunStatus{}, false
	}
	return c.pushed[len(c.pushed)-1], true
}
