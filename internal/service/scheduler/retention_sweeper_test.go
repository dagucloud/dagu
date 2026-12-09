// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

// The sweep removes the finished runs past the server's retention of a DAG
// that does not run again and of a DAG whose definition is gone. It keeps
// what a DAG's own retention keeps, also for another definition that shares
// its run history, and every active run.
func TestRetentionSweeper(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store := filedagrun.NewStore(filepath.Join(dir, "dag-runs"), filedagrun.WithArtifactDir(filepath.Join(dir, "artifacts")))
	repository := persis.NewDAGRunRepository(
		store,
		filedagrun.NewWorkDirStore(filepath.Join(dir, "work"), filepath.Join(dir, "dag-runs")),
		persis.DAGRunRepositoryOptions{},
	)

	createRun := func(dagName, runID string, status ir.Status) {
		t.Helper()
		dag := &ir.DAG{Name: dagName}
		attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		runStatus := ir.InitialStatus(dag)
		runStatus.DAGRunID = runID
		runStatus.Status = status
		require.NoError(t, attempt.Write(ctx, runStatus))
		require.NoError(t, attempt.Close(ctx))
	}
	runIDs := func(dagName string) []string {
		t.Helper()
		statuses, err := repository.RecentStatuses(ctx, dagName, 10)
		require.NoError(t, err)
		ids := make([]string, 0, len(statuses))
		for _, status := range statuses {
			ids = append(ids, status.DAGRunID)
		}
		return ids
	}

	for _, dagName := range []string{"idle", "audit", "service", "deleted", "shared"} {
		createRun(dagName, dagName+"-done", ir.Succeeded)
	}
	createRun("gone.dag", "gone-done", ir.Succeeded)
	createRun("deleted", "deleted-running", ir.Running)

	entries := []DAGEntry{
		{DAG: &ir.DAG{Name: "idle", HistRetentionDays: 3}},
		{DAG: &ir.DAG{Name: "audit", HistRetentionDays: 365}},
		{DAG: &ir.DAG{Name: "service", HistRetentionRuns: 100}},
		// The store keeps the runs of these two names together.
		{DAG: &ir.DAG{Name: "shared", HistRetentionDays: 3}},
		{DAG: &ir.DAG{Name: "shared.yaml", HistRetentionDays: 365}},
	}
	sweeper := newRetentionSweeper(repository, func() []DAGEntry { return entries }, 7)
	// Ten days on, every run is past the server's seven days.
	sweeper.now = func() time.Time { return time.Now().AddDate(0, 0, 10) }

	sweeper.sweep(ctx)

	require.Empty(t, runIDs("idle"))
	require.Equal(t, []string{"audit-done"}, runIDs("audit"))
	require.Equal(t, []string{"service-done"}, runIDs("service"))
	require.Equal(t, []string{"deleted-running"}, runIDs("deleted"))
	require.Empty(t, runIDs("gone.dag"))
	require.Equal(t, []string{"shared-done"}, runIDs("shared"))
}
