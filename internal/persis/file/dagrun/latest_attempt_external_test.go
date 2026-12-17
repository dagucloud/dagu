// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/dagrunindex"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/stretchr/testify/require"
)

// partialStatusLine is what a crash in the middle of a status write leaves.
const partialStatusLine = `{"name":"cut short`

func TestStoreLatestAttemptUsesPersistedLatestPointer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "latest-pointer"}
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	attempt, err := repository.CreateAttempt(ctx, dag, startedAt, "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: attempt.ID(),
		Status:    ir.Succeeded,
		StartedAt: startedAt.Format(time.RFC3339),
	}))
	require.NoError(t, attempt.Close(ctx))

	createStatuslessRunDir(t, baseDir, dag.Name, startedAt.Add(time.Hour), "run-2")

	latest, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{})
	require.NoError(t, err)
	status, err := latest.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "run-1", status.DAGRunID)
	require.Equal(t, ir.Succeeded, status.Status)
}

// ListAttempts lists a run's attempts newest first in the order the store
// created them, including one that holds no status yet, and leaves out a
// hidden attempt.
func TestRepositoryListAttempts(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "list-attempts"}
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	ref := ir.NewDAGRunRef(dag.Name, "run-1")

	first, err := repository.CreateAttempt(ctx, dag, startedAt, ref.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, first.Open(ctx))
	require.NoError(t, first.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: ref.ID, AttemptID: first.ID(), Status: ir.Failed}))
	require.NoError(t, first.Close(ctx))
	hidden, err := repository.CreateAttempt(ctx, dag, startedAt.Add(time.Minute), ref.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, hidden.Hide(ctx))
	statusless, err := repository.CreateAttempt(ctx, dag, startedAt.Add(2*time.Minute), ref.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)

	attempts, err := repository.ListAttempts(ctx, ref)
	require.NoError(t, err)
	ids := make([]string, 0, len(attempts))
	for _, attempt := range attempts {
		ids = append(ids, attempt.ID())
	}
	require.Equal(t, []string{statusless.ID(), first.ID()}, ids)
}

// A newer run without a visible attempt, such as one whose creation was cut
// short, does not hide the latest run when the latest pointer is gone.
func TestStoreLatestAttemptSkipsStatuslessRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "latest-statusless"}
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	attempt, err := repository.CreateAttempt(ctx, dag, startedAt, "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: attempt.ID(),
		Status:    ir.Succeeded,
		StartedAt: startedAt.Format(time.RFC3339),
	}))
	require.NoError(t, attempt.Close(ctx))

	createStatuslessRunDir(t, baseDir, dag.Name, startedAt.Add(time.Hour), "run-2")
	require.NoError(t, os.Remove(filedagrun.LatestAttemptPointerPathForTest(filepath.Join(baseDir, dag.Name, "dag-runs"))))

	latest, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{})
	require.NoError(t, err)
	status, err := latest.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "run-1", status.DAGRunID)
}

// The status file of an attempt is created when the attempt is opened, and
// stays empty until its first status is written. An attempt left there by a
// crash has no status.
func TestStoreEmptyStatusFileHasNoStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "empty-status"}

	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Close(ctx))

	_, err = repository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, "run-1"))
	require.ErrorIs(t, err, dagrun.ErrNoStatusData)
}

// A crash during the first write leaves a line without its newline. An attempt
// with only that line has no status.
func TestStorePartialStatusLineIsNoStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	statusFile := createStatuslessRunDir(t, baseDir, "partial-status", time.Now(), "run-1")
	require.NoError(t, os.WriteFile(statusFile, []byte(partialStatusLine), 0600))

	_, err := repository.FindAttempt(ctx, ir.NewDAGRunRef("partial-status", "run-1"))
	require.ErrorIs(t, err, dagrun.ErrNoStatusData)
}

// The same crash on a later write leaves the status before it readable.
func TestStorePartialLaterLineKeepsStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	statusFile := createStatuslessRunDir(t, baseDir, "partial-later", time.Now(), "run-1")
	line, err := json.Marshal(ir.DAGRunStatus{Name: "partial-later", DAGRunID: "run-1", Status: ir.Running})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(statusFile, append(append(line, '\n'), partialStatusLine...), 0600))

	attempt, err := repository.FindAttempt(ctx, ir.NewDAGRunRef("partial-later", "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Running, status.Status)
}

// A newer run with a partial status does not hide the latest run when the latest
// pointer is gone.
func TestStoreLatestAttemptSkipsPartialStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "latest-partial"}
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	attempt, err := repository.CreateAttempt(ctx, dag, startedAt, "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(ctx))

	statusFile := createStatuslessRunDir(t, baseDir, dag.Name, startedAt.Add(time.Hour), "run-2")
	require.NoError(t, os.WriteFile(statusFile, []byte(partialStatusLine), 0600))
	require.NoError(t, os.Remove(filedagrun.LatestAttemptPointerPathForTest(filepath.Join(baseDir, dag.Name, "dag-runs"))))

	latest, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{})
	require.NoError(t, err)
	status, err := latest.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "run-1", status.DAGRunID)
}

// A DAG without a run has no latest run, while a DAG whose only run holds no
// status yet has one that cannot be read. Callers answer the two differently.
func TestStoreLatestAttemptWithoutStatus(t *testing.T) {
	t.Parallel()

	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	for name, options := range map[string]persis.DAGRunRepositoryOptions{
		"AllHistory": {},
		"Today": {
			LatestStatusToday: true,
			Location:          time.UTC,
			Now:               func() time.Time { return startedAt.Add(time.Hour) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			baseDir := t.TempDir()
			repository := newFileRepository(baseDir, options)

			_, err := repository.LatestAttempt(ctx, "dag", persis.DAGRunLatestAttemptOptions{})
			require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)

			createStatuslessRunDir(t, baseDir, "dag", startedAt, "run-1")
			_, err = repository.LatestAttempt(ctx, "dag", persis.DAGRunLatestAttemptOptions{})
			require.ErrorIs(t, err, dagrun.ErrNoStatusData)
			require.NotErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
		})
	}
}

// A day of runs that cannot be read leaves the latest run unknown, so the
// lookup fails instead of reporting that the DAG has no run.
func TestStoreLatestAttemptUnreadableDay(t *testing.T) {
	persistestutil.SkipIfPOSIXPermissionErrorsUnsupported(t)
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	statusFile := createStatuslessRunDir(t, baseDir, "unreadable-day", time.Now(), "run-1")
	dayDir := filepath.Dir(filepath.Dir(filepath.Dir(statusFile)))
	require.NoError(t, os.Chmod(dayDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dayDir, 0o750) })

	_, err := repository.LatestAttempt(ctx, "unreadable-day", persis.DAGRunLatestAttemptOptions{})
	require.Error(t, err)
	require.NotErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func TestUpdateLatestAttemptPointerHonorsCanceledContext(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := t.TempDir()
	dagName := "latest-pointer-canceled"
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	statusFile := createStatuslessRunDir(t, baseDir, dagName, startedAt, "run-1")
	require.NoError(t, os.WriteFile(statusFile, []byte("{}\n"), 0600))

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	err := filedagrun.UpdateLatestAttemptPointerForTest(canceledCtx, statusFile)
	require.ErrorIs(t, err, context.Canceled)

	dagRunsDir := filepath.Join(baseDir, dagName, "dag-runs")
	pointerFile := filedagrun.LatestAttemptPointerPathForTest(dagRunsDir)
	_, err = os.Stat(pointerFile)
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, filedagrun.UpdateLatestAttemptPointerForTest(ctx, statusFile))
	_, err = os.Stat(pointerFile)
	require.NoError(t, err)
}

func BenchmarkStoreLatestAttemptWithPersistedLatestPointer(b *testing.B) {
	ctx := context.Background()
	baseDir := b.TempDir()
	repository := newFileRepository(baseDir, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "latest-pointer-bench"}
	startedAt := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

	attempt, err := repository.CreateAttempt(ctx, dag, startedAt, "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(b, err)
	require.NoError(b, attempt.Open(ctx))
	require.NoError(b, attempt.Write(ctx, ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: attempt.ID(),
		Status:    ir.Succeeded,
		StartedAt: startedAt.Format(time.RFC3339),
	}))
	require.NoError(b, attempt.Close(ctx))

	for i := range 4000 {
		createStatuslessRunDir(b, baseDir, dag.Name, startedAt.Add(time.Duration(i+1)*time.Second), fmt.Sprintf("run-%d", i+2))
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		latest, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{})
		require.NoError(b, err)
		status, err := latest.ReadStatus(ctx)
		require.NoError(b, err)
		if status.DAGRunID != "run-1" {
			b.Fatalf("unexpected dag-run ID %q", status.DAGRunID)
		}
	}
}

func createStatuslessRunDir(t testing.TB, baseDir, dagName string, ts time.Time, runID string) string {
	t.Helper()

	runDir := filepath.Join(
		baseDir,
		dagName,
		"dag-runs",
		ts.Format("2006"),
		ts.Format("01"),
		ts.Format("02"),
		fmt.Sprintf("dag-run_%s_%s", ts.UTC().Format("20060102_150405Z"), runID),
		fmt.Sprintf("attempt_%s_%06d", ts.UTC().Format("20060102_150405_000Z"), 1),
	)
	require.NoError(t, os.MkdirAll(runDir, 0750))
	return filepath.Join(runDir, filedagrun.JSONLStatusFile)
}

func TestReadOnlyLatestSkipsStalePointerAndEmptyRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	repo := newFileRepository(base, persis.DAGRunRepositoryOptions{
		LatestStatusToday: true, Location: time.UTC, Now: func() time.Time { return now },
	})
	dag := &ir.DAG{Name: "stale"}
	write := func(id string, at time.Time) {
		t.Helper()
		attempt, err := repo.CreateAttempt(ctx, dag, at, id, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: id, AttemptID: attempt.ID(), Status: ir.Succeeded}))
		require.NoError(t, attempt.Close(ctx))
	}
	write("older", now.Add(-time.Hour))
	pointer := filedagrun.LatestAttemptPointerPathForTest(filepath.Join(base, dag.Name, "dag-runs"))
	stale, err := os.ReadFile(pointer)
	require.NoError(t, err)
	write("newer", now)
	require.NoError(t, os.WriteFile(pointer, stale, 0o600))
	// The newest saved run is beyond the former ten-root lookback.
	for i := range 12 {
		createStatuslessRunDir(t, base, dag.Name, now.Add(time.Duration(i+1)*time.Minute), fmt.Sprintf("empty-%d", i))
	}
	for _, all := range []bool{false, true} {
		selected, err := repo.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true, AllHistory: all})
		require.NoError(t, err)
		status, err := selected.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, "newer", status.DAGRunID)
	}
	unchanged, err := os.ReadFile(pointer)
	require.NoError(t, err)
	require.Equal(t, stale, unchanged)
	now = now.AddDate(0, 0, 1)
	_, err = repo.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func TestLatestSkipsExcludedDays(t *testing.T) {
	persistestutil.SkipIfPOSIXPermissionErrorsUnsupported(t)
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	repo := newFileRepository(base, persis.DAGRunRepositoryOptions{
		LatestStatusToday: true, Location: time.UTC, Now: func() time.Time { return now },
	})
	dag := &ir.DAG{Name: "cutoff"}
	yesterday := createStatuslessRunDir(t, base, dag.Name, now.AddDate(0, 0, -1), "yesterday")
	day := filepath.Dir(filepath.Dir(filepath.Dir(yesterday)))
	require.NoError(t, os.Chmod(day, 0o000))
	t.Cleanup(func() { _ = os.Chmod(day, 0o750) })

	opts := persis.DAGRunLatestAttemptOptions{ReadOnly: true}
	_, err := repo.LatestAttempt(ctx, dag.Name, opts)
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	createStatuslessRunDir(t, base, dag.Name, now, "empty")
	_, err = repo.LatestAttempt(ctx, dag.Name, opts)
	require.ErrorIs(t, err, dagrun.ErrNoStatusData)
	today := createStatuslessRunDir(t, base, dag.Name, now.Add(-time.Minute), "today")
	data, err := json.Marshal(ir.DAGRunStatus{Name: dag.Name, DAGRunID: "today", Status: ir.Succeeded})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(today, append(data, '\n'), 0o600))
	selected, err := repo.LatestAttempt(ctx, dag.Name, opts)
	require.NoError(t, err)
	status, err := selected.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "today", status.DAGRunID)
}

func TestReadOnlyLatestDoesNotRefreshPointer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	repository := newFileRepository(base, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "readonly"}
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(ctx))
	pointer := filedagrun.LatestAttemptPointerPathForTest(filepath.Join(base, dag.Name, "dag-runs"))
	require.NoError(t, os.Remove(pointer))

	selected, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
	require.NoError(t, err)
	require.Equal(t, attempt.ID(), selected.ID())
	require.NoFileExists(t, pointer)
}

func TestRecentAttemptsUnindexed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	repository := newFileRepository(base, persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("history", "legacy")
	start := time.Now().UTC().Truncate(time.Second)
	first, err := repository.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, start, root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	reader, ok := persis.RootRunReaderFor(first)
	require.True(t, ok)
	require.NoError(t, first.Open(ctx))
	require.NoError(t, first.Write(ctx, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, AttemptID: first.ID(), Status: ir.Failed}))
	require.NoError(t, first.Close(ctx))

	// An older writer created more attempts than a single directory page.
	// No prefix of filesystem order proves which ones are newest.
	runDir := filepath.Dir(reader.(*filedagrun.Attempt).Dir())
	for i := range 80 {
		name := filedagrun.AttemptDirPrefix + start.Add(time.Duration(i+1)*time.Second).Format("20060102_150405_000Z") + fmt.Sprintf("_legacy%d", i)
		require.NoError(t, os.Mkdir(filepath.Join(runDir, name), 0o750))
	}
	_, _, err = reader.RecentAttempts(ctx, 9)
	require.Error(t, err)

	bounded := persis.WithRecentAttemptsOnly(ctx)
	_, err = repository.FindAttempt(bounded, root)
	require.Error(t, err)
	_, err = repository.LatestAttempt(bounded, root.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
	require.Error(t, err)

	// A retry can publish the recent window, even with an older timestamp.
	retry, err := repository.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, start.Add(-time.Second), root.ID,
		persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	attempts, selected, err := reader.RecentAttempts(ctx, 9)
	require.NoError(t, err)
	require.Equal(t, -1, selected)
	require.Len(t, attempts, 9)
	for i, attempt := range attempts {
		require.NotEqual(t, retry.ID(), attempt.ID())
		require.Equal(t, fmt.Sprintf("legacy%d", 79-i), attempt.ID())
	}

	// None of the indexed slots is saved. A diagnosis must not guess about
	// older slots, but the ordinary lookup still resolves the original run.
	_, err = repository.FindAttempt(bounded, root)
	require.Error(t, err)
	require.NotErrorIs(t, err, dagrun.ErrNoStatusData)
	resolved, err := repository.FindAttempt(ctx, root)
	require.NoError(t, err)
	require.Equal(t, first.ID(), resolved.ID())

	saved, err := repository.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, start.Add(2*time.Minute), root.ID,
		persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, saved.Open(ctx))
	require.NoError(t, saved.Write(ctx, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, AttemptID: saved.ID(), Status: ir.Succeeded}))
	require.NoError(t, saved.Close(ctx))
	resolved, err = repository.FindAttempt(bounded, root)
	require.NoError(t, err)
	require.Equal(t, saved.ID(), resolved.ID())
	resolved, err = repository.LatestAttempt(bounded, root.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
	require.NoError(t, err)
	require.Equal(t, saved.ID(), resolved.ID())

	// A changed run directory invalidates the published window. A read
	// must not silently present a stale history or rebuild it.
	changed := start.Add(time.Hour)
	require.NoError(t, os.Chtimes(runDir, changed, changed))
	_, _, err = reader.RecentAttempts(ctx, 9)
	require.Error(t, err)
}

func TestRootRunReaderKeepsResolvedDirectory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	repository := newFileRepository(base, persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("root", "shared")
	started := time.Now()
	write := func(ref, parent ir.DAGRunRef, retry bool) dagrun.Attempt {
		t.Helper()
		attempt, err := repository.CreateAttempt(ctx, &ir.DAG{Name: ref.Name}, started,
			ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: parent, Retry: retry})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID,
			AttemptID: attempt.ID(), Root: parent, Status: ir.Failed}))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	rootAttempt := write(root, ir.DAGRunRef{}, false)
	child := write(ir.NewDAGRunRef("child", "child"), root, false)
	started = started.Add(time.Minute)
	for range 130 {
		_, err := repository.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, started,
			root.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
		require.NoError(t, err)
		started = started.Add(time.Second)
	}
	hidden, err := repository.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, started,
		root.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, hidden.Hide(ctx))
	resolved, err := repository.FindAttempt(ctx, root)
	require.NoError(t, err)
	require.Equal(t, rootAttempt.ID(), resolved.ID())
	reader, ok := persis.RootRunReaderFor(resolved)
	require.True(t, ok)

	// A newer directory with the same run ID would win another history scan.
	createStatuslessRunDir(t, base, root.Name, started.Add(time.Hour), root.ID)
	_, err = repository.FindAttempt(ctx, root)
	require.ErrorIs(t, err, dagrun.ErrNoStatusData)
	got, err := reader.FindChildAttempt(ctx, "child")
	require.NoError(t, err)
	require.Equal(t, child.ID(), got.ID())
	attempts, selected, err := reader.RecentAttempts(ctx, 9)
	require.NoError(t, err)
	require.Len(t, attempts, 9)
	require.Equal(t, -1, selected)
	for _, attempt := range attempts {
		require.NotEqual(t, hidden.ID(), attempt.ID())
		_, err := attempt.ReadStatus(ctx)
		require.Error(t, err)
	}
}

func TestReadOnlyLatestExcludesBackfillWithoutRefreshingDayIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	repository := newFileRepository(base, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "readonly-backfill"}
	start := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	for i := range dagrunindex.MinRunsForIndex + 1 {
		runID := fmt.Sprintf("run-%d", i)
		attempt, err := repository.CreateAttempt(ctx, dag, start.Add(time.Duration(i)*time.Second),
			runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		status := ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID, AttemptID: attempt.ID(), Status: ir.Succeeded}
		if i > 0 {
			status.BackfillID = "backfill"
		}
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
	}
	index := filepath.Join(base, dag.Name, "dag-runs", "2026", "06", "10", dagrunindex.IndexFileName)
	if err := os.Remove(index); !os.IsNotExist(err) {
		require.NoError(t, err)
	}

	selected, err := repository.LatestAttempt(ctx, dag.Name, persis.DAGRunLatestAttemptOptions{ReadOnly: true})
	require.NoError(t, err)
	status, err := selected.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "run-0", status.DAGRunID)
	require.NoFileExists(t, index)
}

// When a backfill run is newest, a bounded read must not skip a newer live
// run whose newest attempt it cannot establish and select an older one.
func TestBoundedLatestLiveRunOutsideWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	repository := newFileRepository(base, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "bounded-backfill"}
	start := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	write := func(runID string, at time.Time, backfillID string) dagrun.Attempt {
		t.Helper()
		attempt, err := repository.CreateAttempt(ctx, dag, at, runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID,
			AttemptID: attempt.ID(), Status: ir.Succeeded, BackfillID: backfillID}))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	write("older", start, "")
	live := write("live", start.Add(time.Minute), "")
	write("backfill", start.Add(2*time.Minute), "backfill")

	// An older writer left more attempts than a single directory page.
	reader, ok := persis.RootRunReaderFor(live)
	require.True(t, ok)
	runDir := filepath.Dir(reader.(*filedagrun.Attempt).Dir())
	for i := range 80 {
		name := filedagrun.AttemptDirPrefix + start.Add(time.Duration(i+1)*time.Second).Format("20060102_150405_000Z") + fmt.Sprintf("_legacy%d", i)
		require.NoError(t, os.Mkdir(filepath.Join(runDir, name), 0o750))
	}

	opts := persis.DAGRunLatestAttemptOptions{ReadOnly: true}
	_, err := repository.LatestAttempt(persis.WithRecentAttemptsOnly(ctx), dag.Name, opts)
	require.Error(t, err)
	selected, err := repository.LatestAttempt(ctx, dag.Name, opts)
	require.NoError(t, err)
	require.Equal(t, live.ID(), selected.ID())
}
