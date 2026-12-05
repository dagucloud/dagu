// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAbortQueuedDAGRun_PreservesPreviousVisibleAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-1")

	writeAttemptStatus(t, ctx, repository, dag, "run-1", ir.Succeeded, persis.DAGRunCreateAttemptOptions{}, time.Now().Add(-time.Minute))
	writeAttemptStatus(t, ctx, repository, dag, "run-1", ir.Queued, persis.DAGRunCreateAttemptOptions{Retry: true}, time.Now())

	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repository, runRef))

	attempt, err := repository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
}

func TestAbortQueuedDAGRun_RemovesRunWhenQueuedAttemptIsOnlyVisibleAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-2")

	writeAttemptStatus(t, ctx, repository, dag, "run-2", ir.Queued, persis.DAGRunCreateAttemptOptions{}, time.Now())

	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repository, runRef))

	_, err := repository.FindAttempt(ctx, runRef)
	require.Error(t, err)
	assert.True(t, errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData))
}

func TestAbortQueuedDAGRun_RejectsNonQueuedStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-3")

	writeAttemptStatus(t, ctx, repository, dag, "run-3", ir.Running, persis.DAGRunCreateAttemptOptions{}, time.Now())

	err := queue.AbortQueuedDAGRun(ctx, repository, runRef)
	require.Error(t, err)

	var notQueuedErr *queue.DAGRunNotQueuedError
	require.ErrorAs(t, err, &notQueuedErr)
	assert.Equal(t, ir.Running, notQueuedErr.Status)
}

// A run that the restart policy queued stays in the history when it is
// dequeued, as a run an operator stopped. Removing it would let the scheduler
// queue the same run again.
func TestAbortQueuedDAGRun_KeepsRestartRunAsStopped(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-4")

	writeAttemptStatus(t, ctx, repository, dag, "run-4", ir.Queued, persis.DAGRunCreateAttemptOptions{}, time.Now(), func(status *ir.DAGRunStatus) {
		status.TriggerType = ir.TriggerTypeRestart
	})

	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repository, runRef))

	attempt, err := repository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Aborted, status.Status)
	stopped, err := attempt.IsAborting(ctx)
	require.NoError(t, err)
	assert.True(t, stopped, "the dequeue is recorded as a stop request")
}

// A retry-disabled run keeps its only attempt as a readable aborted run,
// without a stop request.
func TestAbortQueuedDAGRun_KeepsRetryDisabledRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-5")

	writeAttemptStatus(t, ctx, repository, dag, "run-5", ir.Queued, persis.DAGRunCreateAttemptOptions{}, time.Now(), func(status *ir.DAGRunStatus) {
		status.RetryDisabled = true
		status.TriggerSubject = &ir.TriggerSubject{Type: "a2a-task", ID: "t1"}
	})

	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repository, runRef))

	attempt, err := repository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Aborted, status.Status)
	assert.True(t, status.RetryDisabled)
	assert.Equal(t, "t1", status.TriggerSubject.ID)
	stopped, err := attempt.IsAborting(ctx)
	require.NoError(t, err)
	assert.False(t, stopped)
}

// A retry is queued on the attempt that already ran. Dequeuing it ends the
// run as aborted and keeps that attempt's steps.
func TestAbortQueuedDAGRun_KeepsQueuedRetryAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := testQueueAbortDAG()
	runRef := ir.NewDAGRunRef(dag.Name, "run-6")

	writeAttemptStatus(t, ctx, repository, dag, "run-6", ir.Failed, persis.DAGRunCreateAttemptOptions{}, time.Now(), func(status *ir.DAGRunStatus) {
		status.Nodes[0].Status = ir.NodeFailed
	})
	attempt, err := repository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	failed, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	admission, err := queue.PrepareRetry(ctx, repository, dag, failed, queue.EnqueueRetryOptions{})
	require.NoError(t, err)
	require.NotNil(t, admission)

	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repository, runRef))

	attempt, err = repository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	assert.Equal(t, failed.AttemptID, attempt.ID())
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Aborted, status.Status)
	assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
	assert.False(t, status.NeverStarted())
	stopped, err := attempt.IsAborting(ctx)
	require.NoError(t, err)
	assert.False(t, stopped)
}

func testQueueAbortDAG() *ir.DAG {
	return &ir.DAG{
		Name: "queue-abort-test",
		Steps: []ir.Step{
			{Name: "step", Command: "echo hi"},
		},
	}
}

func writeAttemptStatus(
	t *testing.T,
	ctx context.Context,
	repository *persis.DAGRunRepository,
	dag *ir.DAG,
	runID string,
	status ir.Status,
	opts persis.DAGRunCreateAttemptOptions,
	ts time.Time,
	mutate ...func(*ir.DAGRunStatus),
) {
	t.Helper()

	attempt, err := repository.CreateAttempt(ctx, dag, ts, runID, opts)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))

	runStatus := ir.InitialStatus(dag)
	runStatus.Status = status
	runStatus.DAGRunID = runID
	runStatus.AttemptID = attempt.ID()
	logPath := filepath.Join(t.TempDir(), runID+".log")
	require.NoError(t, os.WriteFile(logPath, []byte(""), 0o600))
	runStatus.Log = logPath
	if status != ir.Queued {
		runStatus.StartedAt = ts.UTC().Format(time.RFC3339)
	}
	if status == ir.Succeeded || status == ir.Aborted || status == ir.Failed {
		runStatus.FinishedAt = ts.Add(time.Second).UTC().Format(time.RFC3339)
	}
	for _, fn := range mutate {
		fn(&runStatus)
	}

	require.NoError(t, attempt.Write(ctx, runStatus))
	require.NoError(t, attempt.Close(ctx))
}
