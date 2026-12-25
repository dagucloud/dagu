// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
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

// A status write marks a run before it stores the status that makes the run
// a retry candidate. After a crash between the two, the run is no candidate
// and its marker stays for the failure that follows. After a crash before the
// day's candidate file, only the markers find the candidate.
func TestStoreMarkedScanAfterCrash(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	repository, markerDir := newMarkedRepository(root)
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	dag := retryCandidateDAG()

	// The marker of a write that crashed before its status: the run runs.
	pending, pendingStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now, "pending-run", ir.Failed)
	defer func() { require.NoError(t, pending.Close(ctx)) }()
	pendingStatus.Status = ir.Running
	require.NoError(t, pending.Write(ctx, *pendingStatus))

	crashed, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Second), "crashed-run", ir.Failed)
	require.NoError(t, crashed.Close(ctx))
	candidateDir := filepath.Join(root, "dag-runs", dag.Name, "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	entries, err := os.ReadDir(candidateDir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "only the crashed run is a candidate")
	require.NoError(t, os.Remove(filepath.Join(candidateDir, entries[0].Name())))

	assert.Equal(t, []string{"crashed-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
	assert.ElementsMatch(t, []string{"crashed-run", "pending-run"}, markedRunIDs(t, markerDir))

	pendingStatus.Status = ir.Failed
	require.NoError(t, pending.Write(ctx, *pendingStatus))
	assert.ElementsMatch(t, []string{"crashed-run", "pending-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
}

// A run that a writer without markers failed, such as an older version, is
// left to the full scan. With no marker, the marked scan lists nothing: it
// reads no DAG's run history.
func TestStoreFullScanFindsUnmarkedRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	older := newFileRepository(filepath.Join(root, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	attempt, _ := writeRetryCandidateStatus(t, ctx, older, retryCandidateDAG(), now, "failed-run", ir.Failed)
	require.NoError(t, attempt.Close(ctx))

	// A walk of the run history rebuilds a missing candidate folder.
	candidateDir := filepath.Join(root, "dag-runs", "retry-dag", "dag-runs", "2026", "06", "08", ".dagrun.retry-candidates")
	require.NoError(t, os.RemoveAll(candidateDir))
	repository, _ := newMarkedRepository(root)
	from := persis.NewUTC(now.Add(-time.Hour))
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
	assert.NoDirExists(t, candidateDir)
	assert.Equal(t, []string{"failed-run"}, listedRunIDs(t)(repository.ListRetryCandidates(ctx, from)))
	assert.DirExists(t, candidateDir)
}

// A scan removes the marker of a run that is gone or older than the retry
// window, a marker that names no run, and a temporary file older than the
// window that a crashed marker write left. It keeps the marker of a run that
// awaits a retry.
func TestStoreRetryMarkerRemoval(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	repository, markerDir := newMarkedRepository(root)
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	dag := retryCandidateDAG()

	failed, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
	require.NoError(t, failed.Close(ctx))
	old, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(-48*time.Hour), "old-run", ir.Failed)
	require.NoError(t, old.Close(ctx))
	gone, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Second), "gone-run", ir.Failed)
	require.NoError(t, gone.Close(ctx))
	// A removal by a version without markers leaves the marker.
	goneDir, err := filepath.Glob(filepath.Join(root, "dag-runs", dag.Name, "dag-runs", "*", "*", "*", "dag-run_*_gone-run"))
	require.NoError(t, err)
	require.Len(t, goneDir, 1)
	require.NoError(t, os.RemoveAll(goneDir[0]))
	require.ElementsMatch(t, []string{"failed-run", "old-run", "gone-run"}, markedRunIDs(t, markerDir))

	write := func(name string, at time.Time) {
		path := filepath.Join(markerDir, name)
		require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
		require.NoError(t, os.Chtimes(path, at, at))
	}
	write("corrupt.json", now)
	write("abandoned.json.tmp.1", now.Add(-48*time.Hour))
	write("writing.json.tmp.2", now)

	assert.Equal(t, []string{"failed-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, persis.NewUTC(now.Add(-time.Hour)))))
	assert.Equal(t, []string{"failed-run"}, markedRunIDs(t, markerDir))
	assert.NoFileExists(t, filepath.Join(markerDir, "corrupt.json"))
	assert.NoFileExists(t, filepath.Join(markerDir, "abandoned.json.tmp.1"))
	assert.FileExists(t, filepath.Join(markerDir, "writing.json.tmp.2"))
}

// Every removal of a run removes its marker, so the markers stay bounded by
// the stored runs where no scan of the markers runs.
func TestStoreRunRemovalRemovesRetryMarker(t *testing.T) {
	t.Parallel()

	future := time.Now().Add(time.Hour)
	keepNewest := 1
	removals := map[string]func(context.Context, *persis.DAGRunRepository, *ir.DAG) error{
		"delete": func(ctx context.Context, repository *persis.DAGRunRepository, dag *ir.DAG) error {
			return repository.RemoveDAGRun(ctx, ir.NewDAGRunRef(dag.Name, "failed-run"), persis.DAGRunRemoveOptions{})
		},
		"retention by age": func(ctx context.Context, repository *persis.DAGRunRepository, dag *ir.DAG) error {
			_, err := repository.RemoveOldDAGRuns(ctx, dag.Name, 0, persis.DAGRunRetentionOptions{OlderThan: &future})
			return err
		},
		"retention by count": func(ctx context.Context, repository *persis.DAGRunRepository, dag *ir.DAG) error {
			_, err := repository.RemoveOldDAGRuns(ctx, dag.Name, 0, persis.DAGRunRetentionOptions{RetentionRuns: &keepNewest})
			return err
		},
		"retention sweep": func(ctx context.Context, repository *persis.DAGRunRepository, dag *ir.DAG) error {
			_, err := repository.SweepExpiredDAGRuns(ctx, []*ir.DAG{dag})
			return err
		},
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			// The sweep keeps runs for a day, and runs as of two days from
			// now, so that it removes the runs written now.
			repository, markerDir := newMarkedRepositoryWith(t.TempDir(), persis.DAGRunRepositoryOptions{
				LatestStatusToday: true,
				RetentionDays:     1,
				Now:               func() time.Time { return time.Now().AddDate(0, 0, 2) },
			})
			now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
			dag := retryCandidateDAG()
			dag.HistRetentionDays = 1
			failed, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "failed-run", ir.Failed)
			require.NoError(t, failed.Close(ctx))
			newer, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Second), "newer-run", ir.Succeeded)
			require.NoError(t, newer.Close(ctx))
			require.Equal(t, []string{"failed-run"}, markedRunIDs(t, markerDir))

			require.NoError(t, remove(ctx, repository, dag))
			_, err := repository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, "failed-run"))
			require.Error(t, err)
			assert.Empty(t, markedRunIDs(t, markerDir))
		})
	}
}

// A scan removes the marker of a run that awaits no automatic retry once no
// write has marked the run for ten minutes: a run that succeeded, or one that
// used up its retries. A write that fails the run again marks it again.
func TestStoreRetryMarkerSettles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository, markerDir := newMarkedRepository(t.TempDir())
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	dag := retryCandidateDAG()

	settled, settledStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now, "settled-run", ir.Failed)
	settledStatus.Status = ir.Succeeded
	require.NoError(t, settled.Write(ctx, *settledStatus))
	require.NoError(t, settled.Close(ctx))
	exhausted, exhaustedStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(time.Second), "exhausted-run", ir.Failed)
	exhaustedStatus.AutoRetryCount = dag.RetryPolicy.Limit
	require.NoError(t, exhausted.Write(ctx, *exhaustedStatus))
	require.NoError(t, exhausted.Close(ctx))

	markedAt(t, markerDir, time.Now().Add(-9*time.Minute))
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
	assert.ElementsMatch(t, []string{"settled-run", "exhausted-run"}, markedRunIDs(t, markerDir))

	markedAt(t, markerDir, time.Now().Add(-11*time.Minute))
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
	assert.Empty(t, markedRunIDs(t, markerDir))

	retry, err := repository.CreateAttempt(ctx, dag, now, "settled-run", persis.DAGRunCreateAttemptOptions{
		Retry:     true,
		AttemptID: "settled-run-retry",
	})
	require.NoError(t, err)
	require.NoError(t, retry.Open(ctx))
	settledStatus.AttemptID = retry.ID()
	settledStatus.Status = ir.Failed
	require.NoError(t, retry.Write(ctx, *settledStatus))
	require.NoError(t, retry.Close(ctx))
	assert.Equal(t, []string{"settled-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
}

// A dequeue aborts and hides the queued attempt, so the failed attempt
// before it is the latest visible one with a status again. The marked scan,
// like the full scan, gives that attempt no automatic retry, or the dequeue
// would not last, while a later attempt has no status yet as well. A failure
// after the dequeue is retried. Each case adds attempts after a failed first
// one: hidden ones aborted by a dequeue, failed ones, and ones with no status.
// A last attempt with no status then fails, after a scan of each kind, and
// both scans must find it.
func TestStoreMarkedScanMatchesFullScanAroundDequeue(t *testing.T) {
	t.Parallel()

	const (
		hidden     = "hidden"
		failed     = "failed"
		statusless = "statusless"
	)
	cases := map[string]struct {
		attempts []string
		listed   bool
	}{
		"dequeued":                         {attempts: []string{hidden}},
		"retried by hand after a dequeue":  {attempts: []string{hidden, statusless}},
		"dequeued twice, retried by hand":  {attempts: []string{hidden, hidden, statusless}},
		"failed again after a dequeue":     {attempts: []string{hidden, failed}, listed: true},
		"retried after a failed retry":     {attempts: []string{hidden, failed, statusless}, listed: true},
		"retried with no dequeue":          {attempts: []string{statusless}, listed: true},
		"failed again with no dequeue":     {attempts: []string{failed}, listed: true},
		"dequeued after a failed retry":    {attempts: []string{failed, hidden, statusless}},
		"retried by hand after two hidden": {attempts: []string{hidden, failed, hidden, statusless}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			repository, _ := newMarkedRepository(t.TempDir())
			now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
			from := persis.NewUTC(now.Add(-time.Hour))
			dag := retryCandidateDAG()
			first, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "run", ir.Failed)
			require.NoError(t, first.Close(ctx))
			write := func(attempt dagrun.Attempt, status ir.Status) {
				runStatus := ir.InitialStatus(dag)
				runStatus.DAGRunID = "run"
				runStatus.AttemptID = attempt.ID()
				runStatus.Status = status
				require.NoError(t, attempt.Write(ctx, runStatus))
			}
			var last dagrun.Attempt
			for i, kind := range tc.attempts {
				attempt, err := repository.CreateAttempt(ctx, dag, now, "run", persis.DAGRunCreateAttemptOptions{
					Retry:     true,
					AttemptID: fmt.Sprintf("run-retry-%d", i),
				})
				require.NoError(t, err)
				require.NoError(t, attempt.Open(ctx))
				switch kind {
				case statusless:
					last = attempt
					continue
				case hidden:
					write(attempt, ir.Aborted)
				default:
					write(attempt, ir.Failed)
				}
				require.NoError(t, attempt.Close(ctx))
				if kind == hidden {
					require.NoError(t, attempt.Hide(ctx))
				}
			}

			want := []string{}
			if tc.listed {
				want = []string{"run"}
			}
			assert.Equal(t, want, listedRunIDs(t)(repository.ListRetryCandidates(ctx, from)), "full scan")
			assert.Equal(t, want, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)), "marked scan")
			if last == nil {
				return
			}
			write(last, ir.Failed)
			require.NoError(t, last.Close(ctx))
			assert.Equal(t, []string{"run"}, listedRunIDs(t)(repository.ListRetryCandidates(ctx, from)), "full scan after the failure")
			assert.Equal(t, []string{"run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)), "marked scan after the failure")
		})
	}
}

// A scan of the markers reads a marked run again only once its marker,
// directory or status file changes. The test edits the status in place,
// keeping its size and time, so only a scan that reads it sees the edit.
func TestStoreMarkedScanCachesUnchangedRuns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	repository, markerDir := newMarkedRepository(root)
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	attempt, _ := writeRetryCandidateStatus(t, ctx, repository, retryCandidateDAG(), now, "failed-run", ir.Failed)
	require.NoError(t, attempt.Close(ctx))
	assert.Equal(t, []string{"failed-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))

	statusFile := findOnlyStatusFile(t, filepath.Join(root, "dag-runs"))
	info, err := os.Stat(statusFile)
	require.NoError(t, err)
	failed, err := os.ReadFile(statusFile)
	require.NoError(t, err)
	succeeded := bytes.Replace(failed, []byte(`"status":2,`), []byte(`"status":4,`), 1)
	require.NotEqual(t, failed, succeeded)
	edit := func(data []byte, at time.Time) {
		require.NoError(t, os.WriteFile(statusFile, data, 0o600))
		require.NoError(t, os.Chtimes(statusFile, at, at))
	}

	edit(succeeded, info.ModTime())
	assert.Equal(t, []string{"failed-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))

	replaceOnlyMarker(t, markerDir)
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))

	edit(failed, info.ModTime())
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
	edit(failed, info.ModTime().Add(time.Second))
	assert.Equal(t, []string{"failed-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
}

// The first status of a newer attempt changes neither the marker, written
// just before it, nor the run directory or the older attempt's status. A
// scan between the marker and that status must still see the status later.
func TestStoreMarkedScanSeesNewerAttemptStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	repository, markerDir := newMarkedRepository(root)
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	dag := retryCandidateDAG()
	first, firstStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now, "retried-run", ir.Failed)
	firstStatus.Status = ir.Succeeded
	require.NoError(t, first.Write(ctx, *firstStatus))
	require.NoError(t, first.Close(ctx))

	// The newer attempt writes through a store without markers, so only the
	// marker replaced by hand stands for the one its write makes first.
	unmarked := newFileRepository(filepath.Join(root, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	retry, err := unmarked.CreateAttempt(ctx, dag, now, "retried-run", persis.DAGRunCreateAttemptOptions{
		Retry:     true,
		AttemptID: "retried-run-retry",
	})
	require.NoError(t, err)
	require.NoError(t, retry.Open(ctx))
	defer func() { require.NoError(t, retry.Close(ctx)) }()
	replaceOnlyMarker(t, markerDir)
	assert.Empty(t, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))

	status := ir.InitialStatus(dag)
	status.DAGRunID = "retried-run"
	status.AttemptID = retry.ID()
	status.Status = ir.Failed
	require.NoError(t, retry.Write(ctx, status))
	assert.Equal(t, []string{"retried-run"}, listedRunIDs(t)(repository.ListMarkedRetryCandidates(ctx, from)))
}

// newMarkedRepository opens the runs kept in root/dag-runs, with their retry
// markers in root/retry-markers, which it returns.
func newMarkedRepository(root string) (*persis.DAGRunRepository, string) {
	return newMarkedRepositoryWith(root, persis.DAGRunRepositoryOptions{LatestStatusToday: true})
}

// newMarkedRepositoryWith is newMarkedRepository with the given options.
func newMarkedRepositoryWith(root string, options persis.DAGRunRepositoryOptions) (*persis.DAGRunRepository, string) {
	baseDir := filepath.Join(root, "dag-runs")
	markerDir := filepath.Join(root, "retry-markers")
	return persis.NewDAGRunRepository(
		filedagrun.NewStore(baseDir, filedagrun.WithRetryMarkerDir(markerDir)),
		filedagrun.NewWorkDirStore(filepath.Join(root, "dag-run-work"), baseDir),
		options,
	), markerDir
}

// listedRunIDs returns the run IDs of a listing that must succeed.
func listedRunIDs(t *testing.T) func([]*ir.DAGRunStatus, error) []string {
	return func(candidates []*ir.DAGRunStatus, err error) []string {
		t.Helper()
		require.NoError(t, err)
		ids := []string{}
		for _, candidate := range candidates {
			ids = append(ids, candidate.DAGRunID)
		}
		return ids
	}
}

// markedRunIDs returns the IDs of the runs that the markers in dir name.
func markedRunIDs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var ids []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		var marker struct{ Run string }
		require.NoError(t, json.Unmarshal(data, &marker), entry.Name())
		_, runDir, _ := strings.Cut(path.Base(marker.Run), "Z_")
		ids = append(ids, runDir)
	}
	return ids
}

// replaceOnlyMarker replaces the only marker in dir with a copy, as a write
// that marks the run again does.
func replaceOnlyMarker(t *testing.T, dir string) {
	t.Helper()
	markers, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	require.Len(t, markers, 1)
	marker, err := os.ReadFile(markers[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(markers[0]+".new", marker, 0o600))
	require.NoError(t, os.Rename(markers[0]+".new", markers[0]))
}

// markedAt sets the time of every marker in dir to at.
func markedAt(tb testing.TB, dir string, at time.Time) {
	tb.Helper()
	markers, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(tb, err)
	for _, marker := range markers {
		require.NoError(tb, os.Chtimes(marker, at, at))
	}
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
