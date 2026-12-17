// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResumeAdmissionGate(t *testing.T) {
	t.Parallel()
	f := pendingResumeAdmission(t)
	ctx, st := t.Context(), f.status
	closed := errors.New("draining")
	opts := queue.EnqueueRetryOptions{Resume: true, Restore: true, BeforePublish: func() error { return closed }}
	_, err := queue.EnqueueRetry(ctx, f.repository, f.queueStore, nil, st, opts)
	require.ErrorIs(t, err, closed)
	_, err = f.queueStore.EnsureRetryAdmission(ctx, st.Name, queue.PriorityOf(st), st.DAGRun(), admissionIdentity(st))
	require.NoError(t, err)
	created, err := queue.EnqueueRetry(ctx, f.repository, f.queueStore, nil, st, opts)
	require.NoError(t, err)
	require.False(t, created)
	require.NoError(t, file.NewCollection(f.queueDir).Delete(ctx, st.Name+"/.queue-index"))
	_, err = queue.EnqueueRetry(ctx, f.repository, f.queueStore, nil, st, opts)
	require.ErrorIs(t, err, closed)
}

func TestResumeAdmissionDispatchRace(t *testing.T) {
	for _, order := range []string{"dispatch first", "recovery first"} {
		t.Run(order, func(t *testing.T) {
			fixture := pendingResumeAdmission(t)
			repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
			_, err := queueStore.EnsureRetryAdmission(t.Context(), status.Name, queue.PriorityOf(status), status.DAGRun(), admissionIdentity(status))
			require.NoError(t, err)
			items, err := queueStore.List(t.Context(), status.Name)
			require.NoError(t, err)
			require.Len(t, items, 1)
			otherRepository := testutil.NewFileDAGRunRepository(fixture.history, persis.DAGRunRepositoryOptions{})
			otherQueue := store.NewQueueStore(file.NewCollection(fixture.queueDir))
			dispatch := func() error {
				if err := queue.AcknowledgeRetryAdmission(t.Context(), otherRepository, items[0]); err != nil {
					return err
				}
				_, err := otherQueue.DeleteByItemIDs(t.Context(), status.Name, []string{items[0].ID()})
				return err
			}
			if order == "dispatch first" {
				require.NoError(t, dispatch())
				created, err := queue.EnqueueRetry(t.Context(), repository, queueStore, nil, status, queue.EnqueueRetryOptions{Resume: true})
				require.NoError(t, err)
				assert.False(t, created)
			} else {
				entered, release := make(chan struct{}), make(chan struct{})
				blocking := &blockedAdmissionStore{QueueStore: queueStore, entered: entered, release: release}
				recovered := make(chan error, 1)
				go func() {
					created, err := queue.EnqueueRetry(t.Context(), repository, blocking, nil, status, queue.EnqueueRetryOptions{Resume: true})
					assert.False(t, created, "the original item must be reused")
					recovered <- err
				}()
				<-entered
				dispatched := make(chan error, 1)
				go func() { dispatched <- dispatch() }()
				close(release)
				require.NoError(t, <-recovered)
				require.NoError(t, <-dispatched)
			}
			remaining, err := otherQueue.List(t.Context(), status.Name)
			require.NoError(t, err)
			assert.Empty(t, remaining)
			attempt, err := otherRepository.FindAttempt(t.Context(), status.DAGRun())
			require.NoError(t, err)
			latest, err := attempt.ReadStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, ir.Queued, latest.Status, "distributed handoff may leave the source queued")
			assert.True(t, latest.ResumeAdmission.Admitted)
		})
	}
}

// A resume keeps its run's queue priority: it stays ahead of a run queued
// after its checkpoint, unless it resumes a backfill run, which waits behind.
func TestResumeAdmissionPriority(t *testing.T) {
	for _, backfill := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "backfill"}[backfill], func(t *testing.T) {
			fixture := pendingResumeAdmission(t)
			repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
			if backfill {
				_, swapped, err := repository.CompareAndSwapLatestAttemptStatus(t.Context(), status.DAGRun(), status.AttemptID, ir.Queued,
					func(latest *ir.DAGRunStatus) error {
						latest.BackfillID = "backfill-1"
						return nil
					}, persis.DAGRunCompareAndSwapOptions{})
				require.NoError(t, err)
				require.True(t, swapped)
			}
			queuedLater := ir.NewDAGRunRef(status.Name, "queued-later")
			require.NoError(t, queueStore.Enqueue(t.Context(), status.Name, queue.QueuePriorityHigh, queuedLater))
			created, err := queue.EnqueueRetry(t.Context(), repository, queueStore, nil, status, queue.EnqueueRetryOptions{Resume: true})
			require.NoError(t, err)
			require.True(t, created)
			items, err := queueStore.List(t.Context(), status.Name)
			require.NoError(t, err)
			require.Len(t, items, 2)
			first, err := items[0].Data()
			require.NoError(t, err)
			want := status.DAGRun()
			if backfill {
				want = queuedLater
			}
			assert.Equal(t, want, *first)
		})
	}
}

func TestResumeAdmissionAcknowledgedBeforeDelete(t *testing.T) {
	fixture := pendingResumeAdmission(t)
	repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
	_, err := queueStore.EnsureRetryAdmission(t.Context(), status.Name, queue.PriorityOf(status), status.DAGRun(), admissionIdentity(status))
	require.NoError(t, err)
	items, err := queueStore.List(t.Context(), status.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NoError(t, queue.AcknowledgeRetryAdmission(t.Context(), repository, items[0]))
	// Stopping after acknowledgement leaves an ordinary dispatchable item.
	created, err := queue.EnqueueRetry(t.Context(), repository, queueStore, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.NoError(t, err)
	assert.False(t, created)
	attempt, err := repository.FindAttempt(t.Context(), status.DAGRun())
	require.NoError(t, err)
	latest, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	assert.True(t, queue.MatchesRetryAdmission(items[0], latest))
	assert.True(t, latest.ResumeAdmission.Admitted)
	count, err := queueStore.Len(t.Context(), status.Name)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// The dispatcher acknowledges an item on every pass until its launch
// succeeds. Once acknowledged, that must not wait on the dag-run lock that
// status writes of every run of the DAG share.
func TestResumeAdmissionAcknowledgedWithoutLock(t *testing.T) {
	fixture := pendingResumeAdmission(t)
	repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
	created, err := queue.EnqueueRetry(t.Context(), repository, queueStore, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.NoError(t, err)
	require.True(t, created)
	items, err := queueStore.List(t.Context(), status.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NoError(t, queue.AcknowledgeRetryAdmission(t.Context(), repository, items[0]))
	runsDirs, err := filepath.Glob(filepath.Join(fixture.history, "*", "dag-runs"))
	require.NoError(t, err)
	require.Len(t, runsDirs, 1)
	held := dirlock.New(runsDirs[0], nil)
	require.NoError(t, held.Lock(t.Context()))
	t.Cleanup(func() { _ = held.Unlock() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, queue.AcknowledgeRetryAdmission(ctx, repository, items[0]))
}

func TestResumeAdmissionSuperseded(t *testing.T) {
	for _, change := range []string{"attempt", "generation", "aborted", "legacy"} {
		t.Run(change, func(t *testing.T) {
			fixture := pendingResumeAdmission(t)
			repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
			if change == "attempt" {
				attempt, err := repository.CreateAttempt(t.Context(), &ir.DAG{Name: status.Name}, time.Now(), status.DAGRunID, persis.DAGRunCreateAttemptOptions{Retry: true})
				require.NoError(t, err)
				newStatus := *status
				newStatus.AttemptID = attempt.ID()
				newStatus.ResumeAdmission = &ir.ResumeAdmission{ID: "new-attempt-admission"}
				require.NoError(t, attempt.Open(t.Context()))
				require.NoError(t, attempt.Write(t.Context(), newStatus))
				require.NoError(t, attempt.Close(t.Context()))
			} else {
				_, swapped, err := repository.CompareAndSwapLatestAttemptStatus(t.Context(), status.DAGRun(), status.AttemptID, ir.Queued,
					func(latest *ir.DAGRunStatus) error {
						switch change {
						case "generation":
							latest.QueuedAt = "2026-10-22T02:00:00Z"
							latest.ResumeAdmission = &ir.ResumeAdmission{ID: "new-admission"}
						case "aborted":
							latest.Status = ir.Aborted
						case "legacy":
							latest.ResumeAdmission = nil
						}
						return nil
					}, persis.DAGRunCompareAndSwapOptions{})
				require.NoError(t, err)
				require.True(t, swapped)
			}
			created, err := queue.EnqueueRetry(t.Context(), repository, queueStore, nil, status, queue.EnqueueRetryOptions{Resume: true})
			if change == "legacy" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
			}
			assert.False(t, created)
			count, err := queueStore.Len(t.Context(), status.Name)
			require.NoError(t, err)
			assert.Zero(t, count)
		})
	}
}

// Another request changes the admission after publication fails and before
// rollback. The timestamp stays identical so only the admission separates it.
// An acknowledged admission may already be handed off with the run still
// queued; rolling it back to waiting would let a repeat run it again.
func TestResumeAdmissionRollbackIdentity(t *testing.T) {
	for _, change := range []string{"new admission", "acknowledged"} {
		t.Run(change, func(t *testing.T) {
			status := &ir.DAGRunStatus{Name: "resume", DAGRunID: "run", AttemptID: "attempt", Status: ir.Waiting}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			var want *ir.ResumeAdmission
			var queuedAt string
			backend.beforeCAS = func() {
				if backend.casCalls != 3 {
					return
				}
				require.NotNil(t, backend.status.ResumeAdmission)
				queuedAt = backend.status.QueuedAt
				want = &ir.ResumeAdmission{ID: backend.status.ResumeAdmission.ID, Admitted: true}
				if change == "new admission" {
					want = &ir.ResumeAdmission{ID: want.ID + "-new"}
				}
				backend.status.ResumeAdmission = &ir.ResumeAdmission{ID: want.ID, Admitted: want.Admitted}
			}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			failure := errors.New("queue write failed")
			created, err := queue.EnqueueRetry(t.Context(), repository, &failedAdmissionStore{err: failure}, nil, status, queue.EnqueueRetryOptions{Resume: true})
			require.ErrorIs(t, err, failure)
			require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
			assert.False(t, created)
			require.NotNil(t, want)
			assert.Equal(t, ir.Queued, backend.status.Status)
			assert.Equal(t, queuedAt, backend.status.QueuedAt)
			assert.Equal(t, want, backend.status.ResumeAdmission)
		})
	}
}

func TestResumeAdmissionWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		afterCreate  bool
		dropIndex    bool
		expectStale  bool
		expectQueued bool
	}{
		{name: "before create"},
		{name: "after create unindexed", afterCreate: true, dropIndex: true, expectQueued: true},
		{name: "after create indexed", afterCreate: true, expectStale: true, expectQueued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := pendingResumeAdmission(t)
			repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
			status, swapped, err := repository.CompareAndSwapLatestAttemptStatus(t.Context(), status.DAGRun(), status.AttemptID, ir.Queued,
				func(latest *ir.DAGRunStatus) error {
					latest.Status, latest.Resume, latest.ResumeAdmission = ir.Waiting, false, nil
					return nil
				}, persis.DAGRunCompareAndSwapOptions{})
			require.NoError(t, err)
			require.True(t, swapped)
			failure := errors.New("queue write failed")
			failing := &failedAdmissionStore{
				QueueStore:  queueStore,
				queueDir:    fixture.queueDir,
				afterCreate: tc.afterCreate,
				dropIndex:   tc.dropIndex,
				err:         failure,
			}
			created, enqueueErr := queue.EnqueueRetry(t.Context(), repository, failing, nil, status, queue.EnqueueRetryOptions{Resume: true})
			require.ErrorIs(t, enqueueErr, failure)
			assert.False(t, created)
			attempt, err := repository.FindAttempt(t.Context(), status.DAGRun())
			require.NoError(t, err)
			latest, err := attempt.ReadStatusUncached(t.Context())
			require.NoError(t, err)
			if tc.expectStale {
				require.ErrorIs(t, enqueueErr, queue.ErrRetryStaleLatest)
			} else {
				require.NotErrorIs(t, enqueueErr, queue.ErrRetryStaleLatest)
			}
			if tc.expectQueued {
				// The item is already visible on disk; rollback must not write
				// back to status.jsonl after hand-off, and a retry reuses it.
				assert.Equal(t, ir.Queued, latest.Status)
				require.NotNil(t, latest.ResumeAdmission)
			} else {
				assert.Equal(t, ir.Waiting, latest.Status)
				assert.Nil(t, latest.ResumeAdmission)
			}
			if tc.dropIndex {
				unpublished, err := queue.ResumeAdmissionUnpublished(t.Context(), queueStore, nil, latest)
				require.NoError(t, err)
				assert.True(t, unpublished, "unindexed item must still report unpublished before retry")
			}
			created, err = queue.EnqueueRetry(t.Context(), repository, queueStore, nil, latest, queue.EnqueueRetryOptions{Resume: true})
			require.NoError(t, err)
			assert.Equal(t, !tc.afterCreate, created)
			latest, err = attempt.ReadStatusUncached(t.Context())
			require.NoError(t, err)
			unpublished, err := queue.ResumeAdmissionUnpublished(t.Context(), queueStore, nil, latest)
			require.NoError(t, err)
			assert.False(t, unpublished)
			items, err := queueStore.List(t.Context(), status.Name)
			require.NoError(t, err)
			require.Len(t, items, 1)
			matching := 0
			for _, item := range items {
				if queue.MatchesRetryAdmission(item, latest) {
					matching++
				}
			}
			assert.Equal(t, 1, matching, "retry must converge on one matching item")
		})
	}
}

type resumeAdmissionFixture struct {
	repository *persis.DAGRunRepository
	queueStore *store.QueueStore
	status     *ir.DAGRunStatus
	history    string
	queueDir   string
}

func pendingResumeAdmission(t *testing.T) resumeAdmissionFixture {
	t.Helper()
	root := t.TempDir()
	history, queueDir := filepath.Join(root, "history"), filepath.Join(root, "queue")
	repository := testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "resume"}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := &ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Queued,
		Resume: true, QueuedAt: "2026-10-22T01:02:03Z", ResumeAdmission: &ir.ResumeAdmission{ID: "admission-1"}}
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), *status))
	require.NoError(t, attempt.Close(t.Context()))
	return resumeAdmissionFixture{repository, store.NewQueueStore(file.NewCollection(queueDir)), status, history, queueDir}
}

func admissionIdentity(status *ir.DAGRunStatus) queue.RetryAdmissionIdentity {
	return queue.RetryAdmissionIdentity{ID: status.ResumeAdmission.ID, AttemptID: status.AttemptID,
		AttemptKey: status.AttemptKey, QueuedAt: status.QueuedAt, Root: status.Root}
}

type blockedAdmissionStore struct {
	*store.QueueStore
	entered chan struct{}
	release chan struct{}
}

func (s *blockedAdmissionStore) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, ref ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	close(s.entered)
	<-s.release
	return s.QueueStore.EnsureRetryAdmission(ctx, name, priority, ref, identity)
}

type failedAdmissionStore struct {
	*store.QueueStore
	queueDir    string
	afterCreate bool
	dropIndex   bool
	err         error
	stateErr    error
}

func (s *failedAdmissionStore) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, ref ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	if s.afterCreate {
		if _, err := s.QueueStore.EnsureRetryAdmission(ctx, name, priority, ref, identity); err != nil {
			return false, err
		}
		if s.dropIndex {
			if err := file.NewCollection(s.queueDir).Delete(ctx, name+"/.queue-index"); err != nil {
				return false, err
			}
		}
	}
	return false, s.err
}

func (s *failedAdmissionStore) RetryAdmissionState(ctx context.Context, name string, priority queue.QueuePriority, ref ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (queue.RetryAdmissionState, error) {
	if s.stateErr != nil {
		return queue.RetryAdmissionAbsent, s.stateErr
	}
	if s.QueueStore == nil {
		return queue.RetryAdmissionAbsent, nil
	}
	return s.QueueStore.RetryAdmissionState(ctx, name, priority, ref, identity)
}

// If the publisher stalls after making the queue item visible and another
// process takes over the lock, acknowledges the item, and advances the run,
// the publisher writes nothing to the run's status file after hand-off.
func TestResumeAdmissionLockLostDuringPublication(t *testing.T) {
	fixture := pendingResumeAdmission(t)
	repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
	otherRepository := testutil.NewFileDAGRunRepository(fixture.history, persis.DAGRunRepositoryOptions{})
	statusFiles, err := filepath.Glob(filepath.Join(fixture.history, "*", "dag-runs", "*", "*", "*", "*", "*", "status.jsonl"))
	require.NoError(t, err)
	require.Len(t, statusFiles, 1)
	statusFile := statusFiles[0]
	var (
		afterTakeover []byte
		takeoverInfo  os.FileInfo
	)
	takeover := &lockLostAdmissionStore{QueueStore: queueStore, takeover: func() {
		locks, err := filepath.Glob(filepath.Join(fixture.history, "*", "dag-runs", dirlock.LockDirectoryName))
		require.NoError(t, err)
		require.Len(t, locks, 1)
		// A contender that judges the lock stale removes it before claiming it.
		require.NoError(t, os.RemoveAll(locks[0]))
		items, err := queueStore.List(t.Context(), status.Name)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.NoError(t, queue.AcknowledgeRetryAdmission(t.Context(), otherRepository, items[0]))
		_, swapped, err := otherRepository.CompareAndSwapLatestAttemptStatus(t.Context(), status.DAGRun(), status.AttemptID, ir.Queued,
			func(latest *ir.DAGRunStatus) error {
				latest.Status = ir.Running
				return nil
			}, persis.DAGRunCompareAndSwapOptions{})
		require.NoError(t, err)
		require.True(t, swapped)
		afterTakeover, err = os.ReadFile(statusFile)
		require.NoError(t, err)
		takeoverInfo, err = os.Stat(statusFile)
		require.NoError(t, err)
	}}
	created, err := queue.EnqueueRetry(t.Context(), repository, takeover, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.NoError(t, err)
	assert.True(t, created)
	attempt, err := otherRepository.FindAttempt(t.Context(), status.DAGRun())
	require.NoError(t, err)
	latest, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Running, latest.Status, "the stale publisher must not restore its queued snapshot")
	require.NotNil(t, latest.ResumeAdmission)
	assert.True(t, latest.ResumeAdmission.Admitted)
	finalBytes, err := os.ReadFile(statusFile)
	require.NoError(t, err)
	finalInfo, err := os.Stat(statusFile)
	require.NoError(t, err)
	assert.Equal(t, afterTakeover, finalBytes)
	assert.True(t, os.SameFile(takeoverInfo, finalInfo))
}

type lockLostAdmissionStore struct {
	*store.QueueStore
	takeover func()
}

func (s *lockLostAdmissionStore) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, ref ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	created, err := s.QueueStore.EnsureRetryAdmission(ctx, name, priority, ref, identity)
	if err == nil {
		s.takeover()
	}
	return created, err
}

func TestResumeAdmissionNoWriteAfterHandoff(t *testing.T) {
	for _, start := range []string{"waiting", "pending"} {
		t.Run(start, func(t *testing.T) {
			fixture := pendingResumeAdmission(t)
			repository, queueStore, status := fixture.repository, fixture.queueStore, fixture.status
			if start == "waiting" {
				var swapped bool
				var err error
				status, swapped, err = repository.CompareAndSwapLatestAttemptStatus(
					t.Context(), status.DAGRun(), status.AttemptID, ir.Queued,
					func(latest *ir.DAGRunStatus) error {
						latest.Status, latest.Resume, latest.ResumeAdmission = ir.Waiting, false, nil
						return nil
					}, persis.DAGRunCompareAndSwapOptions{},
				)
				require.NoError(t, err)
				require.True(t, swapped)
			}

			statusFiles, err := filepath.Glob(filepath.Join(fixture.history, "*", "dag-runs", "*", "*", "*", "*", "*", "status.jsonl"))
			require.NoError(t, err)
			require.Len(t, statusFiles, 1)
			statusFile := statusFiles[0]

			var (
				beforeBytes []byte
				beforeInfo  os.FileInfo
			)
			observing := &lockLostAdmissionStore{QueueStore: queueStore, takeover: func() {
				attempt, err := repository.FindAttempt(t.Context(), status.DAGRun())
				require.NoError(t, err)
				atHandoff, err := attempt.ReadStatusUncached(t.Context())
				require.NoError(t, err)
				assert.Equal(t, ir.Queued, atHandoff.Status)
				assert.True(t, atHandoff.Resume)
				require.NotNil(t, atHandoff.ResumeAdmission)
				assert.NotEmpty(t, atHandoff.ResumeAdmission.ID)
				assert.False(t, atHandoff.ResumeAdmission.Admitted)
				beforeBytes, err = os.ReadFile(statusFile)
				require.NoError(t, err)
				beforeInfo, err = os.Stat(statusFile)
				require.NoError(t, err)
			}}

			created, err := queue.EnqueueRetry(t.Context(), repository, observing, nil, status, queue.EnqueueRetryOptions{Resume: true})
			require.NoError(t, err)
			assert.True(t, created)
			require.NotEmpty(t, beforeBytes)

			afterBytes, err := os.ReadFile(statusFile)
			require.NoError(t, err)
			afterInfo, err := os.Stat(statusFile)
			require.NoError(t, err)
			assert.Equal(t, beforeBytes, afterBytes, "publisher must not write status after hand-off")
			assert.True(t, os.SameFile(beforeInfo, afterInfo), "publisher must not compact or replace status file after hand-off")
		})
	}
}

func TestResumeAdmissionStallPreservesStatus(t *testing.T) {
	for _, advanced := range []ir.Status{ir.Running, ir.Succeeded} {
		t.Run(advanced.String(), func(t *testing.T) {
			status := &ir.DAGRunStatus{
				Name: "resume", DAGRunID: "run", AttemptID: "attempt",
				Status: ir.Waiting,
			}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			queueStore := store.NewQueueStore(file.NewCollection(t.TempDir()))
			stalled := &lockLostAdmissionStore{QueueStore: queueStore, takeover: func() {
				// Simulate a dispatcher/attempt moving the run past Queued while the
				// publisher is stalled right after making the queue item visible.
				backend.status.Status = advanced
			}}

			created, err := queue.EnqueueRetry(t.Context(), repository, stalled, nil, status, queue.EnqueueRetryOptions{Resume: true})
			require.NoError(t, err)
			assert.True(t, created)
			assert.Equal(t, advanced, backend.status.Status, "stalled publisher must not revert an advanced status back to queued")
		})
	}
}

// If a concurrent publisher finishes publishing and indexing the admission
// (leaving Admitted false) before a failing publisher's rollback runs, rollback
// must refuse and leave status.jsonl untouched.
func TestResumeAdmissionRollbackConcurrentPublish(t *testing.T) {
	status := &ir.DAGRunStatus{Name: "resume", DAGRunID: "run", AttemptID: "attempt", Status: ir.Waiting}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(t.TempDir()))
	backend.beforeCAS = func() {
		if backend.casCalls != 3 {
			return
		}
		// Publisher 2 finishes publishing the exact admission while Publisher 1
		// is about to enter rollback.
		created, err := queueStore.EnsureRetryAdmission(
			t.Context(), backend.status.Name, queue.PriorityOf(backend.status),
			backend.status.DAGRun(), admissionIdentity(backend.status),
		)
		require.NoError(t, err)
		require.True(t, created)
	}

	failure := errors.New("transient queue failure")
	failing := &failedAdmissionStore{QueueStore: queueStore, err: failure}
	created, err := queue.EnqueueRetry(t.Context(), repository, failing, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.ErrorIs(t, err, failure)
	require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
	assert.False(t, created)
	assert.Equal(t, ir.Queued, backend.status.Status)
	require.NotNil(t, backend.status.ResumeAdmission)
	assert.False(t, backend.status.ResumeAdmission.Admitted)
	items, err := queueStore.List(t.Context(), status.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.True(t, queue.MatchesRetryAdmission(items[0], backend.status))
}

func TestResumeAdmissionRollbackStateCheckError(t *testing.T) {
	status := &ir.DAGRunStatus{Name: "resume", DAGRunID: "run", AttemptID: "attempt", Status: ir.Waiting}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(t.TempDir()))
	failure := errors.New("queue write failed")
	stateErr := errors.New("queue state unavailable")
	failing := &failedAdmissionStore{QueueStore: queueStore, err: failure, stateErr: stateErr}

	created, err := queue.EnqueueRetry(t.Context(), repository, failing, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.ErrorIs(t, err, failure)
	require.ErrorIs(t, err, stateErr)
	assert.False(t, created)
	assert.Equal(t, ir.Queued, backend.status.Status, "rollback must not revert status when queue presence cannot be verified")
	require.NotNil(t, backend.status.ResumeAdmission)
}

// When item creation succeeds but updating .queue-index fails, rollback must
// refuse without classifying the local failure as ErrRetryStaleLatest, and a
// retry must reconcile the index without duplicating the item.
func TestResumeAdmissionRollbackUnindexedItem(t *testing.T) {
	queueDir := t.TempDir()
	col := file.NewCollection(queueDir)
	queueStore := store.NewQueueStore(col)
	status := &ir.DAGRunStatus{Name: "resume", DAGRunID: "run", AttemptID: "attempt", Status: ir.Waiting}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

	failure := errors.New("queue index write failed")
	failing := &unindexedFailureAdmissionStore{QueueStore: queueStore, col: col, err: failure}
	created, err := queue.EnqueueRetry(t.Context(), repository, failing, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.ErrorIs(t, err, failure)
	assert.NotErrorIs(t, err, queue.ErrRetryStaleLatest)
	assert.False(t, created)
	assert.Equal(t, ir.Queued, backend.status.Status)
	require.NotNil(t, backend.status.ResumeAdmission)

	unpublished, err := queue.ResumeAdmissionUnpublished(t.Context(), queueStore, nil, backend.status)
	require.NoError(t, err)
	assert.True(t, unpublished)

	created, err = queue.EnqueueRetry(t.Context(), repository, queueStore, nil, backend.status, queue.EnqueueRetryOptions{Resume: true})
	require.NoError(t, err)
	assert.False(t, created)
	unpublished, err = queue.ResumeAdmissionUnpublished(t.Context(), queueStore, nil, backend.status)
	require.NoError(t, err)
	assert.False(t, unpublished)
}

type unindexedFailureAdmissionStore struct {
	*store.QueueStore
	col persis.Collection
	err error
}

func (s *unindexedFailureAdmissionStore) EnsureRetryAdmission(
	ctx context.Context,
	name string,
	priority queue.QueuePriority,
	ref ir.DAGRunRef,
	identity queue.RetryAdmissionIdentity,
) (bool, error) {
	if _, err := s.QueueStore.EnsureRetryAdmission(ctx, name, priority, ref, identity); err != nil {
		return false, err
	}
	if err := s.col.Delete(ctx, name+"/.queue-index"); err != nil {
		return false, err
	}
	return false, s.err
}
