// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/require"
)

func TestRepairStaleLocalRunPreservesRestoredCheckpoint(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	repo := persis.NewDAGRunRepository(filedagrun.NewStore(dir), filedagrun.NewWorkDirStore(filepath.Join(dir, "work"), dir), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "test"}
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name:       dag.Name,
		DAGRunID:   "run-1",
		AttemptID:  attempt.ID(),
		Status:     ir.Running,
		StartedAt:  time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		FinishedAt: stringutil.FormatTime(time.Time{}),
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step-1"},
				Status: ir.NodeRunning,
			},
		},
	}))
	require.NoError(t, attempt.Close(ctx))
	sharedStatus, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)

	previous := *sharedStatus
	previous.QueuedAt = "2026-01-01T00:00:00Z"
	current, repairedNow, err := runtime.RepairStaleLocalRun(ctx, repo, &previous, dag)
	require.NoError(t, err)
	require.False(t, repairedNow)
	require.Equal(t, ir.Running, current.Status)

	repaired, repairedNow, err := runtime.RepairStaleLocalRun(ctx, repo, sharedStatus, dag)
	require.NoError(t, err)
	require.True(t, repairedNow)
	require.NotNil(t, repaired)
	require.NotSame(t, sharedStatus, repaired)
	require.NotSame(t, sharedStatus.Nodes[0], repaired.Nodes[0])

	require.Equal(t, ir.Running, sharedStatus.Status)
	require.Equal(t, ir.NodeRunning, sharedStatus.Nodes[0].Status)
	require.Empty(t, sharedStatus.Nodes[0].Error)

	require.Equal(t, ir.Failed, repaired.Status)
	require.Equal(t, ir.NodeFailed, repaired.Nodes[0].Status)
	require.Equal(t, staleLocalRunErrorText(), repaired.Nodes[0].Error)
	_, swapped, err := repo.CompareAndSwapLatestAttemptStatus(ctx, repaired.DAGRun(), repaired.AttemptID, ir.Failed,
		func(current *ir.DAGRunStatus) error {
			current.RestorationPending = true
			current.Nodes[0].Status = ir.NodeSucceeded
			current.Nodes[0].Restoration = &ir.StepRestoration{AttemptID: attempt.ID(), Reason: "verified"}
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, swapped)

	// A second repair captured Running before the first one, but only
	// reaches persistence after the operator's restoration was acknowledged.
	current, repairedNow, err = runtime.RepairStaleLocalRun(ctx, repo, sharedStatus, dag)
	require.NoError(t, err)
	require.False(t, repairedNow)
	require.True(t, current.RestorationPending)
	saved, err := attempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.True(t, saved.RestorationPending)
	require.Equal(t, ir.NodeSucceeded, saved.Nodes[0].Status)
	require.Equal(t, "verified", saved.Nodes[0].Restoration.Reason)
}

func staleLocalRunErrorText() string {
	return "process terminated unexpectedly - stale local process detected"
}
