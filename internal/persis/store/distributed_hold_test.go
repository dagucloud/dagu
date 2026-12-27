// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

func heldStore(t *testing.T, ttl time.Duration) *store.DispatchTaskStore {
	t.Helper()
	return store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"), store.WithDispatchReservationTTL(ttl))
}

func heldTask(runID string, holdUntil time.Time) *dispatch.DispatchTask {
	return &dispatch.DispatchTask{
		DAGRunID: runID, Target: "dag-" + runID, AttemptID: "attempt-" + runID, AttemptKey: "key-" + runID,
		WorkerSelector: map[string]string{"type": "cpu"},
		HoldUntil:      holdUntil,
	}
}

// A pending task outlives the reservation TTL, held or not: it waits until a
// matching worker claims it or the coordinator drops it. The TTL also ends
// claims, so the clock is a fake one: no time passes between the two claims,
// however slow the host, and the first cannot return to the queue.
func TestDispatchTaskStore_PendingOutlivesReservationTTL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const ttl = time.Minute
		ctx := t.Context()
		s := heldStore(t, ttl)

		require.NoError(t, s.Enqueue(ctx, heldTask("held", time.Now().Add(time.Hour))))
		require.NoError(t, s.Enqueue(ctx, heldTask("plain", time.Time{})))
		time.Sleep(2 * ttl)

		outstanding, err := s.HasOutstandingAttempt(ctx, "key-plain", time.Minute)
		require.NoError(t, err)
		assert.True(t, outstanding)

		var claimedRuns []string
		for range 2 {
			claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "w", PollerID: "p", Labels: map[string]string{"type": "cpu"}})
			require.NoError(t, err)
			require.NotNil(t, claimed)
			claimedRuns = append(claimedRuns, claimed.Task.DAGRunID)
		}
		assert.ElementsMatch(t, []string{"held", "plain"}, claimedRuns)
	})
}

// ListStalePending lists the unheld tasks enqueued before the cutoff and
// leaves them claimable.
func TestDispatchTaskStore_ListStalePending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)

	require.NoError(t, s.Enqueue(ctx, heldTask("held", time.Now().Add(time.Hour))))
	require.NoError(t, s.Enqueue(ctx, heldTask("old", time.Time{})))
	time.Sleep(10 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, s.Enqueue(ctx, heldTask("new", time.Time{})))

	stale, err := s.ListStalePending(ctx, cutoff)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	assert.Equal(t, "old", stale[0].DAGRunID)

	outstanding, err := s.HasOutstandingAttempt(ctx, "key-old", time.Minute)
	require.NoError(t, err)
	assert.True(t, outstanding)
}

// Once its hold has passed, a held task is no longer handed out; it is left
// for the coordinator to fail the run and drop it.
func TestDispatchTaskStore_ExpiredHeldIsListedNotClaimed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)
	now := time.Now()

	require.NoError(t, s.Enqueue(ctx, heldTask("late", now.Add(-time.Minute))))
	require.NoError(t, s.Enqueue(ctx, heldTask("fresh", now.Add(time.Hour))))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "w", PollerID: "p", Labels: map[string]string{"type": "cpu"}})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "fresh", claimed.Task.DAGRunID)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "w", PollerID: "p2", Labels: map[string]string{"type": "cpu"}})
	require.NoError(t, err)
	assert.Nil(t, claimed, "the expired held task is not claimable")

	expired, err := s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	require.Len(t, expired, 1)
	assert.Equal(t, "late", expired[0].DAGRunID)
	assert.Equal(t, map[string]string{"type": "cpu"}, expired[0].WorkerSelector)

	// Listing does not remove; a coordinator that dies between failing the
	// run and dropping the task finds it again.
	expired, err = s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	assert.Len(t, expired, 1)

	outstanding, err := s.HasOutstandingAttempt(ctx, "key-late", time.Hour)
	require.NoError(t, err)
	assert.True(t, outstanding, "a held task is never recycled by the TTL")

	require.NoError(t, s.DeletePending(ctx, "key-late"))
	expired, err = s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	assert.Empty(t, expired)
	outstanding, err = s.HasOutstandingAttempt(ctx, "key-late", time.Hour)
	require.NoError(t, err)
	assert.False(t, outstanding)
}

func TestDispatchTaskStore_DeletePendingLeavesClaimsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)

	require.NoError(t, s.Enqueue(ctx, heldTask("claimed", time.Now().Add(time.Hour))))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "w", PollerID: "p", Labels: map[string]string{"type": "cpu"}})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	require.NoError(t, s.DeletePending(ctx, "key-claimed"))
	require.NoError(t, s.DeletePending(ctx, ""))

	got, err := s.GetClaim(ctx, claimed.ClaimToken)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "claimed", got.Task.DAGRunID)
}

// The hold survives a rebuild of the index from the records on disk.
func TestDispatchTaskStore_HoldSurvivesIndexRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	now := time.Now()
	require.NoError(t, store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(time.Hour)).Enqueue(ctx, heldTask("kept", now.Add(-time.Minute))))

	reopened := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(time.Hour))
	expired, err := reopened.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	require.Len(t, expired, 1)
	assert.Equal(t, "kept", expired[0].DAGRunID)
	assert.WithinDuration(t, now.Add(-time.Minute), expired[0].HoldUntil, time.Second)
}

func boundTask(runID string) *dispatch.DispatchTask {
	task := heldTask(runID, time.Time{})
	task.WorkerSelector = nil
	task.TargetWorkerID, task.BoundNode = "node-a", "node-a"
	return task
}

// ListBoundPending lists the unheld bound tasks enqueued before the cutoff.
func TestDispatchTaskStore_ListBoundPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)

	require.NoError(t, s.Enqueue(ctx, heldTask("unbound", time.Time{})))
	require.NoError(t, s.Enqueue(ctx, boundTask("old")))
	time.Sleep(10 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, s.Enqueue(ctx, boundTask("new")))

	bound, err := s.ListBoundPending(ctx, cutoff)
	require.NoError(t, err)
	require.Len(t, bound, 1)
	assert.Equal(t, "old", bound[0].DAGRunID)
}

// The list has the tasks that another coordinator enqueued since the last one.
func TestDispatchTaskStore_ListBoundPendingOfOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s, other := store.NewDispatchTaskStore(col), store.NewDispatchTaskStore(col)
	bound, err := s.ListBoundPending(ctx, time.Now())
	require.NoError(t, err)
	require.Empty(t, bound)

	require.NoError(t, other.Enqueue(ctx, boundTask("other")))
	store.MarkDispatchIndexReconcileDueForTest(t, s)

	bound, err = s.ListBoundPending(ctx, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, bound, 1)
}

// An expired pending task is no longer claimable, is listed with its reason,
// and stays until deleted; expiring it again changes nothing.
func TestDispatchTaskStore_ExpirePending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)

	require.NoError(t, s.Enqueue(ctx, boundTask("gone")))
	// The store keeps enqueue times in milliseconds, and expires only tasks
	// enqueued before the cutoff, so the cutoff is a millisecond later.
	now := time.Now().Add(time.Millisecond)
	expired, err := s.ExpirePending(ctx, "key-gone", "worker node is offline", now, now)
	require.NoError(t, err)
	assert.True(t, expired)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "node-a", PollerID: "p"})
	require.NoError(t, err)
	assert.Nil(t, claimed, "an expired task is not claimable")

	listed, err := s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "worker node is offline", listed[0].ExpiredReason)

	bound, err := s.ListBoundPending(ctx, now.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, bound, "an expired task is no longer a bound wait")

	expired, err = s.ExpirePending(ctx, "key-gone", "again", now, now)
	require.NoError(t, err)
	assert.True(t, expired)
	listed, err = s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "worker node is offline", listed[0].ExpiredReason, "the first reason stays")

	require.NoError(t, s.DeletePending(ctx, "key-gone"))
	listed, err = s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	assert.Empty(t, listed)
}

// A task a worker claimed first cannot be expired.
func TestDispatchTaskStore_ExpirePendingLosesToClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)

	require.NoError(t, s.Enqueue(ctx, boundTask("taken")))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "node-a", PollerID: "p"})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	expired, err := s.ExpirePending(ctx, "key-taken", "gone", time.Now(), time.Now())
	require.NoError(t, err)
	assert.False(t, expired)
}

// A task enqueued at or after the cutoff, as one requeued after a lapsed
// claim, has not waited the grace and is not expired; an empty reason is
// refused.
func TestDispatchTaskStore_ExpirePendingAfterCutoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)
	cutoff := time.Now().Add(-time.Minute)

	require.NoError(t, s.Enqueue(ctx, boundTask("fresh")))
	expired, err := s.ExpirePending(ctx, "key-fresh", "gone", cutoff, time.Now())
	require.NoError(t, err)
	assert.False(t, expired)

	_, err = s.ExpirePending(ctx, "key-fresh", "", time.Now().Add(time.Minute), time.Now())
	require.Error(t, err)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "node-a", PollerID: "p"})
	require.NoError(t, err)
	assert.NotNil(t, claimed, "a task left alone stays claimable")
}

// An expired task is refused by a claim whose clock is behind the expiry,
// since the expiry does not depend on clocks.
func TestDispatchTaskStore_ExpiredRefusedOnEarlierClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := heldStore(t, time.Hour)
	now := time.Now()

	require.NoError(t, s.Enqueue(ctx, boundTask("skew")))
	expired, err := s.ExpirePending(ctx, "key-skew", "gone", now.Add(time.Minute), now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, expired)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "node-a", PollerID: "p"})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	listed, err := s.ListExpiredHeld(ctx, now)
	require.NoError(t, err)
	require.Len(t, listed, 1, "an expired task is listed before its HoldUntil")
}

// NamespaceTask finds a namespace's pending, held, and claimed tasks, its
// library runs' included, also those another coordinator queued, and names
// the run each starts.
func TestDispatchTaskStore_NamespaceTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(time.Hour))
	other := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(time.Hour))
	has := func(namespaceID string) bool {
		t.Helper()
		found, err := s.NamespaceTask(ctx, namespaceID)
		require.NoError(t, err)
		return found != nil
	}
	require.False(t, has("ops"))

	held := heldTask("held", time.Now().Add(time.Hour))
	held.Namespace = dispatch.NamespaceScope{ID: "ops", Library: true}
	require.NoError(t, other.Enqueue(ctx, held))
	assert.True(t, has("ops"), "a held task of the namespace's library")
	assert.False(t, has("billing"))
	found, err := s.NamespaceTask(ctx, "ops")
	require.NoError(t, err)
	assert.Equal(t, held.DAGRunID, found.DAGRunID)
	assert.Equal(t, held.Target, found.Target)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "w", PollerID: "p", Labels: map[string]string{"type": "cpu"}, Namespaces: true})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.True(t, has("ops"), "a claimed task")

	require.NoError(t, s.DeleteClaim(ctx, claimed.ClaimToken))
	assert.False(t, has("ops"))
}
