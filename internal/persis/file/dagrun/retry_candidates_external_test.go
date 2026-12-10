// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreListRetryCandidatesTracksFailedRunWrites(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()

	successAttempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "success-run", ir.Succeeded)
	defer func() { require.NoError(t, successAttempt.Close(ctx)) }()
	failedAttempt, failedStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Second), "failed-run", ir.Failed)
	defer func() { require.NoError(t, failedAttempt.Close(ctx)) }()

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "failed-run", candidates[0].DAGRunID)
	assert.Equal(t, ir.Failed, candidates[0].Status)
	assert.Equal(t, 2, candidates[0].AutoRetryLimit)
	assert.NotEmpty(t, candidates[0].ProcGroup)

	failedStatus.AutoRetryCount = 1
	require.NoError(t, failedAttempt.Write(ctx, *failedStatus))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, 1, candidates[0].AutoRetryCount)

	failedStatus.Status = ir.Queued
	failedStatus.QueuedAt = now.Add(2 * time.Second).Format(time.RFC3339)
	require.NoError(t, failedAttempt.Write(ctx, *failedStatus))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	assert.Empty(t, candidates)
}

func TestStoreListRetryCandidatesRebuildsMissingCandidateDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()

	attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
	defer func() { require.NoError(t, attempt.Close(ctx)) }()

	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	require.NoError(t, os.RemoveAll(candidateDir))

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "failed-run", candidates[0].DAGRunID)
	require.DirExists(t, candidateDir)
}

func TestStoreListRetryCandidatesRebuildsDirtyCandidateDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()
	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	require.NoError(t, os.MkdirAll(filepath.Dir(candidateDir), 0750))
	require.NoError(t, os.WriteFile(candidateDir, []byte("not a directory"), 0600))

	attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
	defer func() { require.NoError(t, attempt.Close(ctx)) }()

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "failed-run", candidates[0].DAGRunID)
	require.DirExists(t, candidateDir)
}

func TestStoreListRetryCandidatesRebuildsCorruptedCandidateFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()
	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")

	attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
	defer func() { require.NoError(t, attempt.Close(ctx)) }()

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)

	entries, err := os.ReadDir(candidateDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, os.WriteFile(filepath.Join(candidateDir, entries[0].Name()), []byte("{"), 0600))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "failed-run", candidates[0].DAGRunID)
}

func TestStoreListRetryCandidatesRemovesCandidateWhenRunIsGone(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()
	attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
	require.NoError(t, attempt.Close(ctx))

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)

	require.NoError(t, repository.RemoveDAGRun(ctx, ir.NewDAGRunRef(dag.Name, "failed-run"), persis.DAGRunRemoveOptions{}))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	assert.Empty(t, candidates)
}

// A scan reads a candidate file again only once its size or time changes. The
// test edits each file in place to name a run that does not exist, keeping its
// size and time: a scan returns the cached runs until the times change, and
// none after.
func TestStoreListRetryCandidatesCachesUnchangedFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()
	for i := range 8 {
		attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Duration(i)*time.Second), fmt.Sprintf("failed-run-%d", i), ir.Failed)
		require.NoError(t, attempt.Close(ctx))
	}

	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	entries, err := os.ReadDir(candidateDir)
	require.NoError(t, err)
	require.Len(t, entries, 8)

	var candidatePaths []string
	for _, entry := range entries {
		candidatePaths = append(candidatePaths, filepath.Join(candidateDir, entry.Name()))
	}

	from := persis.NewUTC(now.Add(-time.Hour))
	runIDs := func() []string {
		candidates, err := repository.ListRetryCandidates(ctx, from)
		require.NoError(t, err)
		var ids []string
		for _, candidate := range candidates {
			ids = append(ids, candidate.DAGRunID)
		}
		return ids
	}
	want := runIDs()
	require.Len(t, want, 8)

	mtimes := make([]time.Time, len(candidatePaths))
	for i, path := range candidatePaths {
		info, err := os.Stat(path)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, bytes.ReplaceAll(data, []byte("failed-run"), []byte("edited-run")), 0o600))
		require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
		mtimes[i] = info.ModTime()
	}
	assert.Equal(t, want, runIDs())

	for i, path := range candidatePaths {
		later := mtimes[i].Add(time.Second)
		require.NoError(t, os.Chtimes(path, later, later))
	}
	assert.Empty(t, runIDs())
}

// A scan reads a candidate file again once a rename replaces it, as
// WriteFileAtomic does, even when the new file keeps the size and time. The
// replacement names a run that does not exist, so a scan that reads it drops
// that candidate.
func TestStoreListRetryCandidatesRereadsReplacedFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()
	for i := range 2 {
		attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Duration(i)*time.Second), fmt.Sprintf("failed-run-%d", i), ir.Failed)
		require.NoError(t, attempt.Close(ctx))
	}

	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	entries, err := os.ReadDir(candidateDir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	first, err := entries[0].Info()
	require.NoError(t, err)
	second, err := entries[1].Info()
	require.NoError(t, err)
	if os.SameFile(first, second) {
		// Directory listings on some Windows volumes carry no file ID, so
		// only size and time tell a replaced file apart there.
		t.Skip("directory listings on this volume do not identify files")
	}

	from := persis.NewUTC(now.Add(-time.Hour))
	candidates, err := repository.ListRetryCandidates(ctx, from)
	require.NoError(t, err)
	require.Len(t, candidates, 2)

	path := filepath.Join(candidateDir, entries[0].Name())
	info, err := os.Stat(path)
	require.NoError(t, err)
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	tmp := path + ".tmp"
	require.NoError(t, os.WriteFile(tmp, bytes.ReplaceAll(data, []byte("failed-run"), []byte("edited-run")), 0o600))
	require.NoError(t, os.Chtimes(tmp, info.ModTime(), info.ModTime()))
	require.NoError(t, fileutil.Rename(tmp, path))

	candidates, err = repository.ListRetryCandidates(ctx, from)
	require.NoError(t, err)
	assert.Len(t, candidates, 1)
}

func TestStoreListRetryCandidatesBoundsCache(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		limit          int
		candidateCount int
		expectedCache  int
	}{
		{name: "bounded", limit: 2, candidateCount: 3, expectedCache: 2},
		{name: "disabled", limit: 0, candidateCount: 1, expectedCache: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			baseDir := t.TempDir()
			store := filedagrun.NewStore(baseDir, filedagrun.WithRetryCandidateCacheLimit(tt.limit))
			repository := persis.NewDAGRunRepository(
				store,
				filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
				persis.DAGRunRepositoryOptions{LatestStatusToday: true},
			)

			now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
			dag := retryCandidateDAG()
			for i := range tt.candidateCount {
				attempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Duration(i)*time.Second), fmt.Sprintf("failed-run-%d", i), ir.Failed)
				require.NoError(t, attempt.Close(ctx))
			}

			from := persis.NewUTC(now.Add(-time.Hour))
			for range 2 {
				candidates, err := repository.ListRetryCandidates(ctx, from)
				require.NoError(t, err)
				assert.Len(t, candidates, tt.candidateCount)
				assert.Equal(t, tt.expectedCache, filedagrun.RetryCandidateCacheSizeForTest(store))
			}
		})
	}
}

func TestStoreListRetryCandidatesIgnoresChildAttemptStatusFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	parentDAG := retryCandidateDAG()
	parentAttempt, _ := writeRetryCandidateStatus(t, ctx, repository, parentDAG, now, "parent-run", ir.Running)
	defer func() { require.NoError(t, parentAttempt.Close(ctx)) }()

	rootRef := ir.NewDAGRunRef(parentDAG.Name, "parent-run")
	childDAG := retryCandidateDAG()
	childDAG.Name = "child-retry-dag"
	childAttempt, err := repository.CreateAttempt(ctx, childDAG, now.Add(time.Second), "child-run", persis.DAGRunCreateAttemptOptions{
		RootDAGRun: rootRef,
		AttemptID:  "child-attempt",
	})
	require.NoError(t, err)
	require.NoError(t, childAttempt.Open(ctx))
	defer func() { require.NoError(t, childAttempt.Close(ctx)) }()

	childStatus := ir.InitialStatus(childDAG)
	childStatus.DAGRunID = "child-run"
	childStatus.AttemptID = childAttempt.ID()
	childStatus.Status = ir.Failed
	childStatus.StartedAt = now.Add(time.Second).Format(time.RFC3339)
	childStatus.FinishedAt = now.Add(2 * time.Second).Format(time.RFC3339)
	require.NoError(t, childAttempt.Write(ctx, childStatus))

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	assert.Empty(t, candidates)

	runDir := filepath.Join(
		baseDir,
		parentDAG.Name,
		"dag-runs",
		"2026",
		"06",
		"08",
		"dag-run_20260608_120000Z_parent-run",
	)
	require.NoDirExists(t, filepath.Join(runDir, filedagrun.SubDAGRunsDir, ".dagrun.retry-candidates"))
	require.NoDirExists(t, filepath.Join(runDir, filedagrun.LegacySubDAGRunsDir, ".dagrun.retry-candidates"))
}

func TestStoreListRetryCandidatesSkipsUnsettledFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()

	attempt, runStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now, "unsettled-run", ir.Failed)
	defer func() { require.NoError(t, attempt.Close(ctx)) }()

	runStatus.Nodes = []*ir.Node{
		{
			Step:      ir.Step{Name: "act"},
			Status:    ir.NodeFailed,
			Error:     "unconfirmed action",
			Unsettled: true,
		},
	}
	require.NoError(t, attempt.Write(ctx, *runStatus))

	normalAttempt, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Minute), "normal-run", ir.Failed)
	defer func() { require.NoError(t, normalAttempt.Close(ctx)) }()

	candidates, err := repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "normal-run", candidates[0].DAGRunID)

	// Rebuilding the day's candidate directory from persisted status files
	// must continue to exclude the unsettled run.
	candidateDir := filepath.Join(baseDir, dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	require.NoError(t, os.RemoveAll(candidateDir))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "normal-run", candidates[0].DAGRunID)

	// Once a manual retry clears the unsettled marker and fails normally,
	// the run is eligible for automatic retries again.
	runStatus.Nodes[0].Unsettled = false
	require.NoError(t, attempt.Write(ctx, *runStatus))

	candidates, err = repository.ListRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))
	require.NoError(t, err)
	require.Len(t, candidates, 2)
}

func retryCandidateDAG() *ir.DAG {
	return &ir.DAG{
		Name:     "retry-dag",
		Location: "/tmp/retry-dag.yaml",
		RetryPolicy: &ir.DAGRetryPolicy{
			Limit:       2,
			Interval:    time.Minute,
			Backoff:     0,
			MaxInterval: 10 * time.Minute,
		},
	}
}

func writeRetryCandidateStatus(
	t *testing.T,
	ctx context.Context,
	repository *persis.DAGRunRepository,
	dag *ir.DAG,
	ts time.Time,
	runID string,
	status ir.Status,
) (dagrun.Attempt, *ir.DAGRunStatus) {
	t.Helper()

	attempt, err := repository.CreateAttempt(ctx, dag, ts, runID, persis.DAGRunCreateAttemptOptions{
		AttemptID: runID + "-attempt",
	})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))

	runStatus := ir.InitialStatus(dag)
	runStatus.DAGRunID = runID
	runStatus.AttemptID = attempt.ID()
	runStatus.Status = status
	runStatus.StartedAt = ts.Format(time.RFC3339)
	runStatus.FinishedAt = ts.Add(time.Minute).Format(time.RFC3339)
	require.NoError(t, attempt.Write(ctx, runStatus))
	return attempt, &runStatus
}
