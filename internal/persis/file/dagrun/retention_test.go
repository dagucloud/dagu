// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/require"
)

// retentionFixture is a run store whose runs are created at a chosen age.
type retentionFixture struct {
	t     *testing.T
	ctx   context.Context
	store *Store
	now   time.Time
}

func newRetentionFixture(t *testing.T) *retentionFixture {
	t.Helper()
	dir := t.TempDir()
	return &retentionFixture{
		t:     t,
		ctx:   context.Background(),
		store: NewStore(filepath.Join(dir, "dag-runs"), WithArtifactDir(filepath.Join(dir, "artifacts"))),
		now:   time.Now().UTC(),
	}
}

// repository returns a repository over the store on a server that keeps runs
// for serverDays.
func (f *retentionFixture) repository(serverDays int) *persis.DAGRunRepository {
	return persis.NewDAGRunRepository(f.store, nil, persis.DAGRunRepositoryOptions{
		Now:           func() time.Time { return f.now },
		RetentionDays: serverDays,
	})
}

// run creates a run of dag that was created and last updated days ago.
func (f *retentionFixture) run(dag *ir.DAG, runID string, days int, status ir.Status) *Attempt {
	f.t.Helper()
	created := f.now.AddDate(0, 0, -days)
	attempt, err := f.store.CreateAttempt(f.ctx, persis.DAGRunCreateAttemptRequest{DAG: dag, Timestamp: created, DAGRunID: runID})
	require.NoError(f.t, err)
	f.write(attempt.(*Attempt), dag, runID, status, created)
	return attempt.(*Attempt)
}

// write gives attempt a status last updated at the given time.
func (f *retentionFixture) write(attempt *Attempt, dag *ir.DAG, runID string, status ir.Status, updated time.Time) {
	f.t.Helper()
	require.NoError(f.t, attempt.Open(f.ctx))
	runStatus := ir.InitialStatus(dag)
	runStatus.DAGRunID = runID
	runStatus.Status = status
	require.NoError(f.t, attempt.Write(f.ctx, runStatus))
	require.NoError(f.t, attempt.Close(f.ctx))
	require.NoError(f.t, os.Chtimes(attempt.file, updated, updated))
}

// runIDs returns the IDs of the runs that the DAG still holds, oldest first.
func (f *retentionFixture) runIDs(dagName string) []string {
	f.t.Helper()
	root := f.store.dataRoot(dagName)
	paths, err := fileutil.GlobIn(root.dagRunsDir, root.globPattern)
	require.NoError(f.t, err)
	ids := make([]string, 0, len(paths))
	for _, path := range paths {
		run, err := NewDAGRun(path)
		require.NoError(f.t, err)
		ids = append(ids, run.dagRunID)
	}
	return ids
}

// The definitions a sweep is given may be missing or empty, as when the
// scheduler could not load them. A history then keeps what its newest run
// recorded, so the server's shorter retention removes nothing.
func TestSweepKeepsHistoryWithoutDefinitions(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	f.run(&ir.DAG{Name: "audit", HistRetentionDays: 365}, "audit-1", 10, ir.Succeeded)
	f.run(&ir.DAG{Name: "service", HistRetentionRuns: 100}, "service-1", 400, ir.Succeeded)

	result, err := f.repository(7).SweepExpiredDAGRuns(f.ctx, nil)

	require.NoError(t, err)
	require.Zero(t, result)
	require.Equal(t, []string{"audit-1"}, f.runIDs("audit"))
	require.Equal(t, []string{"service-1"}, f.runIDs("service"))
}

// A run created through the coordinator or the API records a DAG without a
// retention. Its history keeps the default 30 days, not the server's 7.
func TestSweepDefaultsUnsetRecordedRetention(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "remote"}
	f.run(dag, "old", 31, ir.Succeeded)
	f.run(dag, "recent", 10, ir.Succeeded)

	result, err := f.repository(7).SweepExpiredDAGRuns(f.ctx, nil)

	require.NoError(t, err)
	require.Equal(t, 1, result.Removed)
	require.Equal(t, []string{"recent"}, f.runIDs("remote"))
}

// A history that neither a definition nor a run tells the retention of is
// left alone.
func TestSweepSkipsHistoryWithoutRecordedDAG(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	attempt := f.run(&ir.DAG{Name: "legacy"}, "legacy-1", 400, ir.Succeeded)
	require.NoError(t, os.Remove(filepath.Join(filepath.Dir(attempt.file), DAGDefinition)))

	result, err := f.repository(7).SweepExpiredDAGRuns(f.ctx, nil)

	require.NoError(t, err)
	require.Equal(t, persis.DAGRunSweepResult{Unknown: 1}, result)
	require.Equal(t, []string{"legacy-1"}, f.runIDs("legacy"))
}

// A definition's retention replaces the recorded one, and definitions that
// keep their runs in one history share the longest retention among them.
func TestSweepAppliesDefinitions(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	f.run(&ir.DAG{Name: "shortened", HistRetentionDays: 365}, "shortened-1", 40, ir.Succeeded)
	f.run(&ir.DAG{Name: "extended"}, "extended-1", 40, ir.Succeeded)
	f.run(&ir.DAG{Name: "counted"}, "counted-1", 40, ir.Succeeded)
	f.run(&ir.DAG{Name: "shared"}, "shared-1", 40, ir.Succeeded)
	f.run(&ir.DAG{Name: "Cased"}, "cased-1", 40, ir.Succeeded)
	f.run(&ir.DAG{Name: "dotted.name"}, "dotted-1", 40, ir.Succeeded)

	result, err := f.repository(7).SweepExpiredDAGRuns(f.ctx, []*ir.DAG{
		{Name: "shortened", HistRetentionDays: 30},
		{Name: "extended", HistRetentionDays: 365},
		{Name: "counted", HistRetentionRuns: 5},
		{Name: "shared", HistRetentionDays: 3},
		{Name: "shared.yaml", HistRetentionDays: 365},
		{Name: "cased", HistRetentionDays: 365},
		{Name: "dotted.name", HistRetentionDays: 365},
	})

	require.NoError(t, err)
	require.Equal(t, 1, result.Removed)
	require.Empty(t, f.runIDs("shortened"))
	require.Equal(t, []string{"extended-1"}, f.runIDs("extended"))
	require.Equal(t, []string{"counted-1"}, f.runIDs("counted"))
	require.Equal(t, []string{"shared-1"}, f.runIDs("shared"))
	require.Equal(t, []string{"cased-1"}, f.runIDs("Cased"))
	require.Equal(t, []string{"dotted-1"}, f.runIDs("dotted.name"))
}

// The next run of a service DAG follows its newest runs, and an operator's
// stop is recorded only there. A sweep that removed them would start a
// stopped service again, so it keeps them, defined or recorded, at any age.
func TestSweepKeepsNewestRunsOfServiceDAG(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	defined := &ir.DAG{Name: "defined", RestartPolicy: ir.RestartPolicyUnlessStopped, HistRetentionDays: 7}
	var newest []string
	for i := range ir.RestartRecentRuns + 2 {
		runID := fmt.Sprintf("run-%02d", i)
		f.run(defined, runID, 100-i, ir.Aborted)
		if i >= 2 {
			newest = append(newest, runID)
		}
	}
	recorded := &ir.DAG{Name: "recorded", RestartPolicy: ir.RestartPolicyUnlessStopped, HistRetentionDays: 7}
	f.run(recorded, "stopped", 40, ir.Aborted)

	result, err := f.repository(7).SweepExpiredDAGRuns(f.ctx, []*ir.DAG{defined})

	require.NoError(t, err)
	require.Equal(t, 2, result.Removed)
	require.Equal(t, newest, f.runIDs("defined"))
	require.Equal(t, []string{"stopped"}, f.runIDs("recorded"))
}

// An operator's removal is not held back by the server's retention.
func TestRemoveOldIgnoresServerRetention(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	f.run(&ir.DAG{Name: "daily"}, "daily-1", 1, ir.Succeeded)

	removed, err := f.repository(30).RemoveOldDAGRuns(f.ctx, "daily", 0, persis.DAGRunRetentionOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"daily-1"}, removed)
	require.Empty(t, f.runIDs("daily"))
}

// Expired runs are removed oldest first, and a dry run reports them without
// removing any.
func TestRemoveExpiredOldestFirst(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	f.run(dag, "newest", 5, ir.Succeeded)
	f.run(dag, "middle", 40, ir.Succeeded)
	f.run(dag, "oldest", 400, ir.Succeeded)
	root := f.store.dataRoot(dag.Name)
	cutoff := persis.NewUTC(f.now.AddDate(0, 0, -30))

	wouldRemove, err := root.removeOldBefore(f.ctx, cutoff, true)
	require.NoError(t, err)
	require.Equal(t, []string{"oldest", "middle"}, wouldRemove)
	require.Len(t, f.runIDs(dag.Name), 3)

	removed, err := root.removeOldBefore(f.ctx, cutoff, false)
	require.NoError(t, err)
	require.Equal(t, []string{"oldest", "middle"}, removed)
	require.Equal(t, []string{"newest"}, f.runIDs(dag.Name))
}

// A retry holds an attempt directory before it writes its first status. The
// run is kept, though its latest status is old and final.
func TestRemoveExpiredSkipsStatuslessRetry(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	f.run(dag, "retried", 40, ir.Failed)
	_, err := f.store.CreateAttempt(f.ctx, persis.DAGRunCreateAttemptRequest{DAG: dag, Timestamp: f.now, DAGRunID: "retried", Retry: true})
	require.NoError(t, err)

	result, err := f.store.dataRoot(dag.Name).removeExpired(f.ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{})

	require.NoError(t, err)
	require.Zero(t, result)
	require.Equal(t, []string{"retried"}, f.runIDs(dag.Name))
}

// A sub-run can be retried long after its root ended. The root is kept
// while a sub-run is active.
func TestRemoveExpiredSkipsRootWithActiveSubRun(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "parent"}
	f.run(dag, "root", 40, ir.Succeeded)
	child := &ir.DAG{Name: "child"}
	sub, err := f.store.CreateAttempt(f.ctx, persis.DAGRunCreateAttemptRequest{
		DAG:        child,
		Timestamp:  f.now,
		DAGRunID:   "sub",
		RootDAGRun: ir.NewDAGRunRef(dag.Name, "root"),
	})
	require.NoError(t, err)
	f.write(sub.(*Attempt), child, "sub", ir.Running, f.now.AddDate(0, 0, -40))

	result, err := f.store.dataRoot(dag.Name).removeExpired(f.ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{})

	require.NoError(t, err)
	require.Zero(t, result)
	require.Equal(t, []string{"root"}, f.runIDs(dag.Name))
}

// A run that cannot be read does not keep the runs after it from being
// removed.
func TestRemoveExpiredContinuesPastUnreadableRun(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	f.run(dag, "first", 42, ir.Succeeded)
	broken := f.run(dag, "broken", 41, ir.Succeeded)
	f.run(dag, "last", 40, ir.Succeeded)
	updated := f.now.AddDate(0, 0, -41)
	require.NoError(t, os.WriteFile(broken.file, []byte("{not a status\n"), 0600))
	require.NoError(t, os.Chtimes(broken.file, updated, updated))

	result, err := f.store.dataRoot(dag.Name).removeExpired(f.ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{})

	require.Equal(t, 2, result.Removed)
	require.Equal(t, 1, result.Failed+result.Skipped)
	if result.Failed > 0 {
		require.Error(t, err)
	}
	require.Equal(t, []string{"broken"}, f.runIDs(dag.Name))
}

// A removal that takes long gives the lock of the history up between runs,
// so a run of the DAG is created before the removal ends.
func TestRemoveExpiredLetsRunCreationThrough(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "busy"}
	const expired = 40
	for i := range expired {
		f.run(dag, fmt.Sprintf("old-%03d", i), 40, ir.Succeeded)
	}

	removing := make(chan struct{})
	e := &expiry{
		root:   f.store.dataRoot(dag.Name),
		cutoff: f.now.AddDate(0, 0, -30),
		hold:   10 * time.Millisecond,
		hooks: persis.DAGRunRemovalHooks{
			Prepare: func(context.Context, persis.DAGRunRemoval) error {
				select {
				case removing <- struct{}{}:
				default:
				}
				time.Sleep(5 * time.Millisecond)
				return nil
			},
		},
	}
	done := make(chan error, 1)
	go func() {
		err := e.run(f.ctx)
		e.unlock(f.ctx)
		done <- err
	}()

	<-removing
	_, err := f.store.CreateAttempt(f.ctx, persis.DAGRunCreateAttemptRequest{DAG: dag, Timestamp: f.now, DAGRunID: "new"})
	require.NoError(t, err)
	select {
	case <-done:
		t.Fatal("the removal ended before the run was created")
	default:
	}

	require.NoError(t, <-done)
	require.Equal(t, expired, e.result.Removed)
}

// A cancelled removal stops at the run it is on.
func TestRemoveExpiredStopsOnCancel(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	for i := range 5 {
		f.run(dag, fmt.Sprintf("old-%d", i), 40+i, ir.Succeeded)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()

	result, err := f.store.dataRoot(dag.Name).removeExpired(ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{
		Removed: func(context.Context, persis.DAGRunRemoval) error {
			cancel()
			return nil
		},
	})

	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, result.Removed)
	require.Len(t, f.runIDs(dag.Name), 4)
}

// A hook that panics leaves the history unlocked, so the runs of the DAG
// keep starting.
func TestRemoveExpiredUnlocksOnPanic(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	f.run(dag, "old", 40, ir.Succeeded)

	require.Panics(t, func() {
		_, _ = f.store.dataRoot(dag.Name).removeExpired(f.ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{
			Prepare: func(context.Context, persis.DAGRunRemoval) error { panic("hook failed") },
		})
	})

	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	_, err := f.store.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{DAG: dag, Timestamp: f.now, DAGRunID: "new"})
	require.NoError(t, err)
}

// A run whose cleanup fails once it is removed counts as removed, and the
// error reports the cleanup.
func TestRemoveExpiredReportsFailedCleanup(t *testing.T) {
	t.Parallel()
	f := newRetentionFixture(t)
	dag := &ir.DAG{Name: "daily"}
	f.run(dag, "old", 40, ir.Succeeded)
	cleanupErr := errors.New("work directory is busy")

	result, err := f.store.dataRoot(dag.Name).removeExpired(f.ctx, f.now.AddDate(0, 0, -30), 0, false, persis.DAGRunRemovalHooks{
		Removed: func(context.Context, persis.DAGRunRemoval) error { return cleanupErr },
	})

	require.ErrorIs(t, err, cleanupErr)
	require.Equal(t, persis.DAGRunExpiryResult{Removed: 1}, result)
	require.Empty(t, f.runIDs(dag.Name))
}
