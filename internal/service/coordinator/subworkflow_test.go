// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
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
	checkpoint   *ir.DAGRunStatus
}

func (*borrowedDispatcher) Dispatch(context.Context, dispatch.DispatchRequest) error {
	return nil
}

func (d *borrowedDispatcher) Cleanup(context.Context) error {
	d.cleanupCalls++
	return nil
}

func (d *borrowedDispatcher) GetDAGRunStatus(
	_ context.Context,
	name string,
	id string,
	root *ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	if s := d.checkpoint; s != nil && s.Name == name && s.DAGRunID == id && root != nil && s.Root == *root {
		return &dispatch.DAGRunStatusResult{Found: true, Status: s}, nil
	}
	return &dispatch.DAGRunStatusResult{}, nil
}

func (*borrowedDispatcher) RequestCancel(context.Context, string, string, *ir.DAGRunRef) error {
	return nil
}

// A runner of a worker pushes the status of a child run to the coordinator
// and writes none to the local store. With ConfirmRecord, the result of a
// fresh child run names the attempt of the child only when its last push
// carried a final status and the coordinator answered it naming that attempt
// as saved. It names none when a coordinator that predates the answer names
// no attempt, when the answer names another attempt, such as a newer attempt
// of the same run that took the record, when the last push failed after an
// earlier update was saved, or when the last push was Queued, as for a child
// that waits for a retry by its parent.
func TestSubWorkflowRunnerConfirmsRecordOnWorker(t *testing.T) {
	t.Parallel()

	const (
		succeeds = "name: worker-tool\nsteps:\n  - name: work\n    run: echo ok\n"
		retries  = "name: worker-retry\nsteps:\n  - name: work\n    run: exit 1\n    retry_policy:\n      limit: 1\n      interval_sec: 30\n"
	)
	th := test.Setup(t)
	root := ir.NewDAGRunRef("worker-root", uuid.Must(uuid.NewV7()).String())
	parent := ir.NewDAGRunRef("worker-parent", uuid.Must(uuid.NewV7()).String())
	run := func(yaml string, externalRetry bool, answer func(ir.DAGRunStatus) (string, error)) (*ir.RunStatus, []ir.DAGRunStatus) {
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
		child := th.DAG(t, yaml)
		runID := uuid.Must(uuid.NewV7()).String()
		result, _ := runner.Run(th.Context, runtimeexec.SubWorkflowRequest{
			DAG: child.DAG, RootDAGRun: root, ParentDAGRun: parent, RunID: runID,
			ConfirmRecord: true, ExternalStepRetry: externalRetry,
		})
		require.NotNil(t, result)
		_, err = th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runID)
		require.Error(t, err, "the worker keeps no local status of the child run")
		pushed := coord.pushes()
		require.NotEmpty(t, pushed, "the child run pushed its status")
		last := pushed[len(pushed)-1]
		require.Equal(t, root, last.Root)
		require.Equal(t, parent, last.Parent)
		return result, pushed
	}
	saves := func(status ir.DAGRunStatus) (string, error) { return status.AttemptID, nil }

	result, pushed := run(succeeds, false, saves)
	require.NotEmpty(t, result.AttemptID)
	assert.Equal(t, pushed[len(pushed)-1].AttemptID, result.AttemptID)

	result, _ = run(succeeds, false, func(ir.DAGRunStatus) (string, error) { return "", nil })
	assert.Empty(t, result.AttemptID, "an older coordinator names no saved attempt")

	result, _ = run(succeeds, false, func(ir.DAGRunStatus) (string, error) { return "newer-attempt", nil })
	assert.Empty(t, result.AttemptID, "the coordinator saved another attempt")

	result, pushed = run(succeeds, false, func(status ir.DAGRunStatus) (string, error) {
		if status.Status.IsTerminal() {
			return "", errors.New("coordinator unavailable")
		}
		return status.AttemptID, nil
	})
	require.Greater(t, len(pushed), 1, "an update was saved before the final push")
	assert.Empty(t, result.AttemptID, "the final push failed")

	result, pushed = run(retries, true, saves)
	require.Equal(t, ir.Queued, pushed[len(pushed)-1].Status, "the child waits for a retry by its parent")
	assert.Empty(t, result.AttemptID, "a queued child has no final status")
}

func TestSubWorkflowRunnerRestoresInlineChildOnWorker(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)
	root := ir.NewDAGRunRef("worker-root", "root-run")
	child := th.DAG(t, `name: child
artifacts:
  enabled: true
steps:
  - name: restored
    run: exit 1
  - name: next
    run: echo done
`)
	saved := ir.InitialStatus(child.DAG)
	saved.Root, saved.Parent = root, root
	saved.DAGRunID, saved.AttemptID = "child-run", "saved-attempt"
	saved.Status, saved.RestorationPending = ir.Failed, true
	saved.ArchiveDir = filepath.Join(t.TempDir(), "coordinator")
	workerDir := t.TempDir()
	saved.Nodes[0].Status = ir.NodeSucceeded
	saved.Nodes[1].Status = ir.NodeFailed
	coord := &workerCoordinator{
		answer: func(s ir.DAGRunStatus) (string, error) { return s.AttemptID, nil },
	}
	factory := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
		Dispatcher: coord, StatusPusher: coord, WorkerID: "worker-1",
		DAGRunMgr: th.DAGRunMgr, DAGRepository: th.DAGRepository, DAGRunArtifactDir: workerDir,
	})
	ctx := runctx.WithContext(th.Context, runctx.Context{RetryPath: dagrun.RetryPath{
		Hops: []dagrun.RetryHop{{Step: "child", RunID: saved.DAGRunID}}, Leaf: dagrun.RetryLeafRestore,
	}})
	runner, err := factory(ctx)
	require.NoError(t, err)

	// A parallel call reuses its other results on the same isolated worker.
	sibling := ir.InitialStatus(child.DAG)
	sibling.Root, sibling.Parent = root, root
	sibling.DAGRunID, sibling.Status, sibling.Params = "sibling-run", ir.Succeeded, "ITEM=other"
	coord.checkpoint = &sibling
	reused, err := runner.Run(ctx, runtimeexec.SubWorkflowRequest{
		DAG: child.DAG, RootDAGRun: root, ParentDAGRun: root, RunID: sibling.DAGRunID, Reuse: true,
	})
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, reused.Status)
	require.Equal(t, sibling.Params, reused.Params)
	require.Empty(t, coord.pushes())

	coord.checkpoint = &saved
	result, err := runner.Run(ctx, runtimeexec.SubWorkflowRequest{
		DAG: child.DAG, RootDAGRun: root, ParentDAGRun: root, RunID: saved.DAGRunID, ConfirmRecord: true,
	})
	require.NoError(t, err, "the worker must not rerun the restored step")
	require.Equal(t, ir.Succeeded, result.Status)
	require.Equal(t, saved.AttemptID, result.AttemptID)
	pushed := coord.pushes()
	require.NotEmpty(t, pushed)
	relative, err := filepath.Rel(workerDir, pushed[len(pushed)-1].ArchiveDir)
	require.NoError(t, err)
	require.True(t, filepath.IsLocal(relative), "worker staged artifacts outside its own base: %s", relative)
	require.NoDirExists(t, saved.ArchiveDir)
}

// workerCoordinator stands in for the coordinator of a worker: it answers
// each pushed status as answer does.
type workerCoordinator struct {
	borrowedDispatcher
	answer func(ir.DAGRunStatus) (string, error)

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
	return c.answer(status)
}

func (c *workerCoordinator) pushes() []ir.DAGRunStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ir.DAGRunStatus(nil), c.pushed...)
}
