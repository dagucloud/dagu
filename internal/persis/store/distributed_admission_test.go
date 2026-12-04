// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

func TestDispatchAdmissionStore_ReserveAdmissionRejectsDuplicateAcrossStores(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	first, second := stores.first, stores.second
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 2)

	results := reserveAdmissionConcurrently(ctx, req, first, second)

	require.Len(t, results, 2)
	assert.Equal(t, 1, countReservedDecisions(results))
	assert.Equal(t, 1, countRejectReason(results, dispatch.DispatchAdmissionRejectedDuplicate))
}

func TestDispatchAdmissionStore_ReserveAdmissionHonorsQueueCapacityAcrossStores(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	first, second := stores.first, stores.second

	results := make([]admissionReserveResult, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0] = reserveAdmission(ctx, first, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1))
	}()
	go func() {
		defer wg.Done()
		results[1] = reserveAdmission(ctx, second, dispatchAdmissionRequest("queue-a", "attempt-key-b", "attempt-b", 1))
	}()
	wg.Wait()

	assert.Equal(t, 1, countReservedDecisions(results))
	assert.Equal(t, 1, countRejectReason(results, dispatch.DispatchAdmissionRejectedNoCapacity))
}

func TestDispatchAdmissionStore_ReserveAdmissionCountsOldHighSlotsAfterConcurrencyDecrease(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first

	for i, attempt := range []string{"a", "b", "c"} {
		result := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-"+attempt, "attempt-"+attempt, 3))
		require.NoError(t, result.err)
		require.True(t, result.decision.Reserved, "initial reservation %d should fit", i)
	}

	result := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-d", "attempt-d", 2))
	require.NoError(t, result.err)
	require.False(t, result.decision.Reserved)
	assert.Equal(t, dispatch.DispatchAdmissionRejectedNoCapacity, result.decision.Reason)
}

func TestDispatchAdmissionStore_ReserveAdmissionCountsNonAdmissionOccupancy(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	req.NonAdmissionOccupancy = 1

	result := reserveAdmission(ctx, s, req)

	require.NoError(t, result.err)
	require.False(t, result.decision.Reserved)
	assert.Equal(t, dispatch.DispatchAdmissionRejectedNoCapacity, result.decision.Reason)
}

func TestDispatchAdmissionStore_ReserveAdmissionCountsLegacyPendingClaimAndLease(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	leaseStore := stores.leaseStore
	require.NoError(t, s.Enqueue(ctx, dispatchAdmissionTask("queue-a", "legacy-pending-attempt", "legacy-pending")))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "legacy-lease-attempt",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-legacy"),
		Root:            ir.NewDAGRunRef("dag-a", "run-legacy"),
		AttemptID:       "legacy-lease",
		QueueName:       "queue-a",
		WorkerID:        "worker-a",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	result := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-new", "attempt-new", 2))

	require.NoError(t, result.err)
	require.False(t, result.decision.Reserved)
	assert.Equal(t, dispatch.DispatchAdmissionRejectedNoCapacity, result.decision.Reason)
}

// A legacy pending task keeps its queue slot past the reservation TTL, since
// it still waits for a worker to start it.
func TestDispatchAdmissionStore_ReserveAdmissionCountsLongPendingLegacyTask(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	s := store.NewDispatchTaskStore(
		backend.Collection("dispatch_tasks"),
		store.WithDispatchAdmissionLiveness(
			store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases")),
			store.NewActiveDistributedRunStore(backend.Collection("active_runs")),
		),
		store.WithDispatchReservationTTL(25*time.Millisecond),
	)
	require.NoError(t, s.Enqueue(ctx, dispatchAdmissionTask("queue-a", "legacy-pending-attempt", "legacy-pending")))
	time.Sleep(50 * time.Millisecond)

	req := dispatchAdmissionRequest("queue-a", "attempt-key-new", "attempt-new", 1)
	req.StaleThreshold = 25 * time.Millisecond
	result := reserveAdmission(ctx, s, req)

	require.NoError(t, result.err)
	require.False(t, result.decision.Reserved)
	assert.Equal(t, dispatch.DispatchAdmissionRejectedNoCapacity, result.decision.Reason)
}

func TestDispatchAdmissionStore_BindAdmissionIsIdempotentForSameToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)

	task := dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID)
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             task,
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID:     "worker-a",
		PollerID:     "poller-a",
		ClaimTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             task,
	}))
	require.NoError(t, s.DeleteClaim(ctx, claimed.ClaimToken))
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             task,
	}))

	claimedAgain, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID:     "worker-a",
		PollerID:     "poller-a",
		ClaimTimeout: time.Minute,
	})
	require.NoError(t, err)
	assert.Nil(t, claimedAgain)
}

func TestDispatchAdmissionStore_BindAndClaimConcurrently(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)

	var (
		wg       sync.WaitGroup
		bindErr  error
		claimed  *dispatch.ClaimedDispatchTask
		claimErr error
	)
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		bindErr = s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
			ReservationToken: result.decision.ReservationToken,
			Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
		})
	}()
	go func() {
		defer wg.Done()
		<-start
		claimed, claimErr = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-a",
			PollerID: "poller-a",
		})
	}()
	close(start)
	wg.Wait()

	require.NoError(t, bindErr)
	require.NoError(t, claimErr)
	if claimed == nil {
		var err error
		claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-a",
			PollerID: "poller-a",
		})
		require.NoError(t, err)
	}
	require.NotNil(t, claimed)
	assert.Equal(t, req.AttemptKey, claimed.Task.AttemptKey)

	outstanding, err := s.CountOutstandingByQueue(ctx, req.QueueName, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, outstanding)

	next, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-b", PollerID: "poller-b"})
	require.NoError(t, err)
	assert.Nil(t, next)
}

func TestDispatchAdmissionStore_BindAdmissionRequiresMatchingSlotAndToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	require.NoError(t, s.FinalizeAdmissionAttempt(ctx, req.AttemptKey))

	err := s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	})

	require.Error(t, err)
}

func TestDispatchAdmissionStore_BindAdmissionRejectsExpiredReservation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	dispatchCol := backend.Collection("dispatch_tasks")
	leaseStore := store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases"))
	activeStore := store.NewActiveDistributedRunStore(backend.Collection("active_runs"))
	s := store.NewDispatchTaskStore(
		dispatchCol,
		store.WithDispatchAdmissionLiveness(leaseStore, activeStore),
		store.WithDispatchReservationTTL(25*time.Millisecond),
	)
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	req.StaleThreshold = 25 * time.Millisecond
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)

	time.Sleep(50 * time.Millisecond)

	err := s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	})

	require.ErrorIs(t, err, dispatch.ErrDispatchAdmissionNotFound)
}

func TestDispatchAdmissionStore_FinalizeAdmissionAttemptReleasesSlot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first

	first := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1))
	require.NoError(t, first.err)
	require.True(t, first.decision.Reserved)

	full := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-b", "attempt-b", 1))
	require.NoError(t, full.err)
	require.False(t, full.decision.Reserved)

	require.NoError(t, s.FinalizeAdmissionAttempt(ctx, "attempt-key-a"))

	second := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-b", "attempt-b", 1))
	require.NoError(t, second.err)
	require.True(t, second.decision.Reserved)
}

func TestDispatchAdmissionStore_ReserveAdmissionRequiresLivenessStores(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	_, err := s.ReserveAdmission(ctx, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1))

	require.ErrorIs(t, err, dispatch.ErrDispatchAdmissionLivenessNotConfigured)
}

type admissionReserveResult struct {
	decision *dispatch.DispatchAdmissionDecision
	err      error
}

type dispatchAdmissionTestStores struct {
	first       *store.DispatchTaskStore
	second      *store.DispatchTaskStore
	leaseStore  *store.DAGRunLeaseStore
	activeStore *store.ActiveDistributedRunStore
}

func newDispatchAdmissionTestStores(t *testing.T) dispatchAdmissionTestStores {
	t.Helper()

	backend := testutil.NewMemoryBackend()
	dispatchCol := backend.Collection("dispatch_tasks")
	leaseStore := store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases"))
	activeStore := store.NewActiveDistributedRunStore(backend.Collection("active_runs"))
	first := store.NewDispatchTaskStore(dispatchCol, store.WithDispatchAdmissionLiveness(leaseStore, activeStore))
	second := store.NewDispatchTaskStore(dispatchCol, store.WithDispatchAdmissionLiveness(leaseStore, activeStore))
	return dispatchAdmissionTestStores{
		first:       first,
		second:      second,
		leaseStore:  leaseStore,
		activeStore: activeStore,
	}
}

func dispatchAdmissionRequest(queueName, attemptKey, attemptID string, maxConcurrency int) dispatch.DispatchAdmissionRequest {
	return dispatch.DispatchAdmissionRequest{
		QueueName:      queueName,
		MaxConcurrency: maxConcurrency,
		AttemptKey:     attemptKey,
		AttemptID:      attemptID,
		DAGRun:         ir.NewDAGRunRef("dag-a", "run-"+attemptID),
		StaleThreshold: time.Minute,
	}
}

func dispatchAdmissionTask(queueName, attemptKey, attemptID string) *dispatch.DispatchTask {
	return &dispatch.DispatchTask{
		Operation:  dispatch.DispatchOperationRetry,
		DAGRunID:   "run-" + attemptID,
		Target:     "dag-a",
		Definition: "steps:\n- command: echo ok\n",
		AttemptID:  attemptID,
		AttemptKey: attemptKey,
		QueueName:  queueName,
	}
}

func reserveAdmission(ctx context.Context, s dispatch.DispatchAdmissionStore, req dispatch.DispatchAdmissionRequest) admissionReserveResult {
	decision, err := s.ReserveAdmission(ctx, req)
	return admissionReserveResult{decision: decision, err: err}
}

func reserveAdmissionConcurrently(ctx context.Context, req dispatch.DispatchAdmissionRequest, stores ...dispatch.DispatchAdmissionStore) []admissionReserveResult {
	results := make([]admissionReserveResult, len(stores))
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func(idx int, admissionStore dispatch.DispatchAdmissionStore) {
			defer wg.Done()
			results[idx] = reserveAdmission(ctx, admissionStore, req)
		}(i, s)
	}
	wg.Wait()
	return results
}

func countReservedDecisions(results []admissionReserveResult) int {
	var count int
	for _, result := range results {
		if result.err == nil && result.decision != nil && result.decision.Reserved {
			count++
		}
	}
	return count
}

func countRejectReason(results []admissionReserveResult, reason dispatch.DispatchAdmissionRejectReason) int {
	var count int
	for _, result := range results {
		if result.err == nil && result.decision != nil && !result.decision.Reserved && result.decision.Reason == reason {
			count++
		}
	}
	return count
}

// An admitted run counts once in its queue's occupancy at every step of its
// worker's handoff: while its task waits, while a worker claims it, once the
// worker's lease is written beside the claim, and after the claim is gone.
func TestDispatchAdmissionStore_OccupancyCountsRunOnceAcrossHandoff(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	occupancy := func(step string) {
		t.Helper()
		count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
		require.NoError(t, err)
		assert.Equal(t, 1, count, step)
	}
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	occupancy("reserved")
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	}))
	occupancy("waiting for a worker")

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a", ClaimTimeout: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	occupancy("claimed")
	now := time.Now().UTC().UnixMilli()
	require.NoError(t, stores.leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: req.AttemptKey, DAGRun: req.DAGRun, Root: req.DAGRun, AttemptID: req.AttemptID,
		QueueName: "queue-a", WorkerID: "worker-a", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	occupancy("claimed and leased")
	require.NoError(t, s.DeleteClaim(ctx, claimed.ClaimToken))
	occupancy("leased")

	require.NoError(t, s.FinalizeAdmissionAttempt(ctx, req.AttemptKey))
	require.NoError(t, stores.leaseStore.Delete(ctx, req.AttemptKey))
	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Zero(t, count, "ended")
}

// beforeClaimsList runs hook once, before the first listing of the claims.
type beforeClaimsList struct {
	persis.Collection
	hook func()
}

func (c *beforeClaimsList) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	if q.Prefix == "claims/" && c.hook != nil {
		hook := c.hook
		c.hook = nil
		hook()
	}
	return c.Collection.List(ctx, q)
}

// A claimed task that returns to the queue while the cleanup reads the
// claims keeps its reservation: the cleanup misses it among the claims, as
// it is gone there, but finds it queued again, so the queue stays full.
func TestDispatchAdmissionStore_CleanupKeepsTaskRequeuedDuringRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a", ClaimTimeout: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	time.Sleep(50 * time.Millisecond)

	col.hook = func() { require.NoError(t, s.ReleaseClaim(ctx, claimed.ClaimToken)) }
	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", 25*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// Another project's tasks and leases do not fill a queue of the same name.
func TestDispatchAdmissionStore_OccupancyKeepsProjectsApart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	weather := dispatch.ProjectScope{ID: "weather"}
	task := dispatchAdmissionTask("queue-a", "weather-pending", "weather-pending")
	task.Project = weather
	require.NoError(t, stores.first.Enqueue(ctx, task))
	now := time.Now().UTC().UnixMilli()
	require.NoError(t, stores.leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "weather-lease", DAGRun: ir.NewDAGRunRef("dag-a", "run-weather"), AttemptID: "weather-lease",
		QueueName: "queue-a", WorkerID: "worker-a", ClaimedAt: now, LastHeartbeatAt: now, Project: weather,
	}))

	count, err := stores.first.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = stores.first.AdmissionOccupancy(ctx, weather, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

// A cleanup that finds a reservation stale drops its slot only while the
// slot is still that reservation's: another dispatch that took the freed
// slot meanwhile, through another cleanup, keeps it.
func TestDispatchAdmissionStore_CleanupKeepsSlotTakenMeanwhile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	stale := dispatchAdmissionRequest("queue-a", "attempt-key-stale", "attempt-stale", 1)
	stale.StaleThreshold = 25 * time.Millisecond
	result := reserveAdmission(ctx, s, stale)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	time.Sleep(50 * time.Millisecond)

	// While this cleanup weighs the stale reservation, another dispatch's
	// cleanup drops it, and that dispatch takes the freed slot.
	col.hook = func() {
		next := dispatchAdmissionRequest("queue-a", "attempt-key-next", "attempt-next", 1)
		next.StaleThreshold = 25 * time.Millisecond
		taken := reserveAdmission(ctx, s, next)
		require.NoError(t, taken.err)
		require.True(t, taken.decision.Reserved)
		require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
			ReservationToken: taken.decision.ReservationToken,
			Task:             dispatchAdmissionTask("queue-a", next.AttemptKey, next.AttemptID),
		}))
	}
	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", 25*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// newHookedAdmissionStore returns a store whose reservations go stale after
// 25ms, on a collection that runs a hook before it lists the claims.
func newHookedAdmissionStore(t *testing.T) (*store.DispatchTaskStore, *beforeClaimsList, *store.DAGRunLeaseStore) {
	t.Helper()
	backend := testutil.NewMemoryBackend()
	col := &beforeClaimsList{Collection: backend.Collection("dispatch_tasks")}
	leases := store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases"))
	s := store.NewDispatchTaskStore(col,
		store.WithDispatchAdmissionLiveness(leases, store.NewActiveDistributedRunStore(backend.Collection("active_runs"))),
		store.WithDispatchReservationTTL(25*time.Millisecond),
	)
	return s, col, leases
}

// A retry that reserves the same attempt again, while a cleanup weighs the
// attempt's stale reservation, keeps its reservation and binds.
func TestDispatchAdmissionStore_CleanupKeepsRetriedAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	req.StaleThreshold = 25 * time.Millisecond
	first := reserveAdmission(ctx, s, req)
	require.NoError(t, first.err)
	require.True(t, first.decision.Reserved)
	time.Sleep(50 * time.Millisecond)

	var retry admissionReserveResult
	col.hook = func() { retry = reserveAdmission(ctx, s, req) }
	_, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", 25*time.Millisecond)
	require.NoError(t, err)
	require.NoError(t, retry.err)
	require.True(t, retry.decision.Reserved)
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: retry.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	}))
}

// A task dispatched without a reservation counts once while a worker takes
// it: when its claim returns to the queue during the count, and while its
// claim and lease both exist.
func TestDispatchAdmissionStore_OccupancyCountsUnreservedTaskOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, leases := newHookedAdmissionStore(t)
	require.NoError(t, s.Enqueue(ctx, dispatchAdmissionTask("queue-a", "attempt-key-a", "attempt-a")))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a", ClaimTimeout: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	now := time.Now().UTC().UnixMilli()
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "attempt-key-a", DAGRun: ir.NewDAGRunRef("dag-a", "run-attempt-a"), AttemptID: "attempt-a",
		QueueName: "queue-a", WorkerID: "worker-a", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "claimed and leased")
	require.NoError(t, leases.Delete(ctx, "attempt-key-a"))

	col.hook = func() { require.NoError(t, s.ReleaseClaim(ctx, claimed.ClaimToken)) }
	count, err = s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "returned to the queue during the count")
}

// An unreadable admission attempt does not stop the count.
func TestDispatchAdmissionStore_OccupancySkipsUnreadableAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	col := backend.Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col, store.WithDispatchAdmissionLiveness(
		store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases")),
		store.NewActiveDistributedRunStore(backend.Collection("active_runs")),
	))
	require.NoError(t, col.Put(ctx, &persis.Record{
		ID: "admissions/attempts/broken", Data: []byte("{"), CreatedAt: time.Now().Add(-time.Hour), UpdatedAt: time.Now().Add(-time.Hour),
	}))

	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Zero(t, count)
}

// afterActiveRunGet runs hook once, after the lookup of an active run that
// skip lookups follow. A lookup of an active run is the last check a cleanup
// makes before it drops a reservation.
type afterActiveRunGet struct {
	dispatch.ActiveDistributedRunStore
	skip int
	hook func()
}

func (a *afterActiveRunGet) Get(ctx context.Context, attemptKey string) (*dispatch.ActiveDistributedRun, error) {
	run, err := a.ActiveDistributedRunStore.Get(ctx, attemptKey)
	if a.hook != nil && a.skip > 0 {
		a.skip--
	} else if a.hook != nil {
		hook := a.hook
		a.hook = nil
		hook()
	}
	return run, err
}

// A reservation that its dispatch binds after a cleanup's last check finds
// no task keeps its slot: the cleanup drops the attempt only as it read it.
func TestDispatchAdmissionStore_CleanupKeepsReservationBoundMeanwhile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	active := &afterActiveRunGet{ActiveDistributedRunStore: store.NewActiveDistributedRunStore(backend.Collection("active_runs"))}
	s := store.NewDispatchTaskStore(backend.Collection("dispatch_tasks"),
		store.WithDispatchAdmissionLiveness(store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases")), active))
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1)
	result := reserveAdmission(ctx, s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	time.Sleep(50 * time.Millisecond)

	// The cleanup checks twice, the second time with a fresh listing of the
	// claims; the bind comes after the second.
	active.skip = 1
	active.hook = func() {
		require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
			ReservationToken: result.decision.ReservationToken,
			Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
		}))
	}
	// The scheduler's threshold is shorter than the store's, so this check
	// finds the reservation stale while the bind does not.
	count, err := s.AdmissionOccupancy(ctx, dispatch.ProjectScope{}, "queue-a", 25*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}
