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
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/queue"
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

func TestRetryAttemptKeepsSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "guarded-retry"}
	const runID = "run"
	timestamp := time.Now()
	attempt, err := repository.CreateAttempt(ctx, dag, timestamp, runID, persis.DAGRunCreateAttemptOptions{AttemptID: "source"})
	require.NoError(t, err)
	source := ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID, AttemptID: attempt.ID(), Status: ir.Failed}
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, source))
	require.NoError(t, attempt.Close(ctx))

	changed := source
	changed.QueuedAt = "2026-12-17T01:00:00Z"
	_, err = repository.CreateAttempt(ctx, dag, timestamp, runID,
		persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: "wrong-generation", RetrySource: &changed})
	require.ErrorIs(t, err, dagrun.ErrRetrySourceChanged)
	next, err := repository.CreateAttempt(ctx, dag, timestamp, runID,
		persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: "accepted", RetrySource: &source})
	require.NoError(t, err)
	require.Equal(t, "accepted", next.ID())
	_, err = repository.CreateAttempt(ctx, dag, timestamp, runID,
		persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: "independent", RetrySource: &source})
	require.ErrorIs(t, err, dagrun.ErrRetrySourceChanged)
}

func TestRetryIgnoresExpiredEmptyAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repository := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "guarded-retry"}
	const runID = "run"
	stale := time.Now().Add(-filedagrun.LockStaleThreshold - time.Second)
	attempt, err := repository.CreateAttempt(ctx, dag, stale.Add(-time.Second), runID, persis.DAGRunCreateAttemptOptions{AttemptID: "source"})
	require.NoError(t, err)
	source := ir.DAGRunStatus{Name: dag.Name, DAGRunID: runID, AttemptID: attempt.ID(), Status: ir.Failed}
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, source))
	require.NoError(t, attempt.Close(ctx))
	opts := persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: "retry", UniqueAttemptID: true, RetrySource: &source}
	abandoned, err := repository.CreateAttempt(ctx, dag, stale, runID, opts)
	require.NoError(t, err)
	recovered, err := repository.CreateAttempt(ctx, dag, time.Now(), runID, opts)
	require.NoError(t, err)
	initial := source
	initial.AttemptID, initial.Status = recovered.ID(), ir.Running
	require.NoError(t, abandoned.Open(ctx))
	require.ErrorIs(t, abandoned.Write(ctx, initial), dagrun.ErrRetrySourceChanged)
	require.NoError(t, abandoned.Close(ctx))
	require.NoError(t, recovered.Open(ctx))
	require.NoError(t, recovered.Write(ctx, initial))
	require.NoError(t, recovered.Close(ctx))
	current, err := repository.FindAttempt(ctx, source.DAGRun())
	require.NoError(t, err)
	require.Equal(t, recovered.ID(), current.ID())
}

func TestMixedRetryAdmission(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"direct first", "queue first", "expired reservation"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			var followed []string
			repo := newFileRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
				OnRetry: func(_ context.Context, status *ir.DAGRunStatus) error {
					followed = append(followed, status.AttemptID)
					return nil
				},
			})
			items := store.NewQueueStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionQueue))
			dag := &ir.DAG{Name: "mixed", Queue: "queue"}
			now := time.Now()
			attempt, err := repo.CreateAttempt(ctx, dag, now.Add(-2*filedagrun.LockStaleThreshold), "run", persis.DAGRunCreateAttemptOptions{AttemptID: "source"})
			require.NoError(t, err)
			source := ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Failed}
			require.NoError(t, attempt.Open(ctx))
			require.NoError(t, attempt.Write(ctx, source))
			require.NoError(t, attempt.Close(ctx))
			reserve := func(at time.Time) (dagrun.Attempt, error) {
				return repo.CreateAttempt(ctx, dag, at, source.DAGRunID,
					persis.DAGRunCreateAttemptOptions{AttemptID: "direct", Retry: true, UniqueAttemptID: true, RetrySource: &source})
			}
			var direct dagrun.Attempt
			if order != "queue first" {
				reservedAt := now
				if order == "expired reservation" {
					reservedAt = now.Add(-filedagrun.LockStaleThreshold - time.Second)
				}
				direct, err = reserve(reservedAt)
				require.NoError(t, err)
				require.NoError(t, direct.Open(ctx))
			}
			generation, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, dag, &source, queue.EnqueueRetryOptions{})
			if order == "direct first" {
				require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
				require.Empty(t, generation)
				initial := source
				initial.AttemptID, initial.Status = direct.ID(), ir.NotStarted
				require.NoError(t, direct.Write(ctx, initial))
				initial.Status = ir.Running
				require.NoError(t, direct.Write(ctx, initial))
				require.NoError(t, direct.Close(ctx))
				require.Equal(t, []string{direct.ID()}, followed)
			} else {
				require.NoError(t, err)
				require.NotEmpty(t, generation)
				if order == "queue first" {
					_, err := reserve(now)
					require.ErrorIs(t, err, dagrun.ErrRetrySourceChanged)
				} else {
					initial := source
					initial.AttemptID, initial.Status = direct.ID(), ir.NotStarted
					require.ErrorIs(t, direct.Write(ctx, initial), dagrun.ErrRetrySourceChanged)
					require.ErrorIs(t, direct.Write(ctx, initial), dagrun.ErrRetrySourceChanged)
					require.NoError(t, direct.Close(ctx))
				}
			}
			current, err := repo.FindAttempt(ctx, source.DAGRun())
			require.NoError(t, err)
			saved, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			length, err := items.Len(ctx, dag.Queue)
			require.NoError(t, err)
			if order == "direct first" {
				require.Equal(t, direct.ID(), current.ID())
				require.Equal(t, ir.Failed, saved.Status)
				require.Zero(t, length)
			} else {
				require.Equal(t, source.AttemptID, current.ID())
				require.Equal(t, ir.Queued, saved.Status)
				require.Equal(t, generation, saved.QueuedAt)
				require.Equal(t, 1, length)
				require.Equal(t, []string{source.AttemptID}, followed)
			}
		})
	}
}
