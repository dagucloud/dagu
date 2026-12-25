// Copyright The Dagu Authors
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

// A dequeue aborts and hides the queued attempt, so the failed attempt
// before it is the latest visible one with a status again. The status read
// for a retry gives that attempt none, as the full scan does, or the dequeue
// would not last, while a later attempt has no status yet as well. A failure
// after the dequeue is retried. Each case adds attempts after a failed first
// one: hidden ones aborted by a dequeue, failed ones, and ones with no
// status. A last attempt with no status then fails, and both reads must
// find it.
func TestStoreLatestRetryStatusAroundDequeue(t *testing.T) {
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
			repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
			now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
			from := persis.NewUTC(now.Add(-time.Hour))
			dag := retryCandidateDAG()
			ref := ir.NewDAGRunRef(dag.Name, "run")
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
			status, err := repository.LatestRetryStatus(ctx, ref, "", from)
			require.NoError(t, err)
			if tc.listed {
				require.NotNil(t, status)
				assert.Equal(t, ir.Failed, status.Status)
			} else {
				assert.Nil(t, status, "a dequeue leaves the run no automatic retry")
			}
			if last == nil {
				return
			}
			write(last, ir.Failed)
			require.NoError(t, last.Close(ctx))
			assert.Equal(t, []string{"run"}, listedRunIDs(t)(repository.ListRetryCandidates(ctx, from)), "full scan after the failure")
			status, err = repository.LatestRetryStatus(ctx, ref, "", from)
			require.NoError(t, err)
			require.NotNil(t, status)
			assert.Equal(t, last.ID(), status.AttemptID)
			assert.Equal(t, ir.Failed, status.Status)
		})
	}
}

// The status read for a retry finds no run that is gone or older than the
// retry window, and no status in a run whose only attempt holds none yet.
func TestStoreLatestRetryStatusWithoutStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	dag := retryCandidateDAG()

	old, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now.Add(-2*time.Hour), "old-run", ir.Failed)
	require.NoError(t, old.Close(ctx))
	gone, _ := writeRetryCandidateStatus(t, ctx, repository, dag, now, "gone-run", ir.Failed)
	require.NoError(t, gone.Close(ctx))
	require.NoError(t, repository.RemoveDAGRun(ctx, ir.NewDAGRunRef(dag.Name, "gone-run"), persis.DAGRunRemoveOptions{}))
	_, err := repository.CreateAttempt(ctx, dag, now, "new-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	for _, id := range []string{"old-run", "gone-run", "unknown-run"} {
		_, err := repository.LatestRetryStatus(ctx, ir.NewDAGRunRef(dag.Name, id), "", from)
		assert.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound, id)
	}
	_, err = repository.LatestRetryStatus(ctx, ir.NewDAGRunRef(dag.Name, "new-run"), "", from)
	assert.ErrorIs(t, err, dagrun.ErrNoStatusData)
	status, err := repository.LatestRetryStatus(ctx, ir.NewDAGRunRef(dag.Name, "old-run"), "", persis.NewUTC(now.Add(-3*time.Hour)))
	require.NoError(t, err)
	assert.Equal(t, "old-run", status.DAGRunID)
}

// Given the attempt that an event said failed, the status read for a retry
// finds no status while the run does not list that attempt yet, or lists it
// as newer than the latest attempt with a status, as a network file system
// can show another host's writes late. Given an older attempt, it reads the
// latest status.
func TestStoreLatestRetryStatusOfAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	from := persis.NewUTC(now.Add(-time.Hour))
	dag := retryCandidateDAG()
	ref := ir.NewDAGRunRef(dag.Name, "run")
	first, firstStatus := writeRetryCandidateStatus(t, ctx, repository, dag, now, "run", ir.Failed)
	require.NoError(t, first.Close(ctx))
	latestAttempt := func(attemptID string) (string, error) {
		status, err := repository.LatestRetryStatus(ctx, ref, attemptID, from)
		if err != nil {
			return "", err
		}
		return status.AttemptID, nil
	}

	_, err := latestAttempt("run-retry")
	assert.ErrorIs(t, err, dagrun.ErrNoStatusData, "attempt not listed yet")

	retry, err := repository.CreateAttempt(ctx, dag, now.Add(2*time.Minute), "run", persis.DAGRunCreateAttemptOptions{
		Retry:     true,
		AttemptID: "run-retry",
	})
	require.NoError(t, err)
	_, err = latestAttempt(retry.ID())
	assert.ErrorIs(t, err, dagrun.ErrNoStatusData, "attempt with no status yet")
	got, err := latestAttempt(first.ID())
	require.NoError(t, err)
	assert.Equal(t, first.ID(), got)

	retryStatus := *firstStatus
	retryStatus.AttemptID = retry.ID()
	retryStatus.Status = ir.Running
	require.NoError(t, retry.Open(ctx))
	require.NoError(t, retry.Write(ctx, retryStatus))
	require.NoError(t, retry.Close(ctx))
	for _, attemptID := range []string{retry.ID(), first.ID(), ""} {
		got, err := latestAttempt(attemptID)
		require.NoError(t, err)
		assert.Equal(t, retry.ID(), got, attemptID)
	}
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
