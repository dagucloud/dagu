// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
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

	outstanding, err := s.CountOutstandingByQueue(ctx, dispatch.NamespaceScope{}, req.QueueName, time.Minute)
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

	return dispatchAdmissionTestStoresOn(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
}

func dispatchAdmissionTestStoresOn(dispatchCol persis.Collection) dispatchAdmissionTestStores {
	backend := testutil.NewMemoryBackend()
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

// afterActiveRunGet runs hook once, after the first lookup of an active run,
// the last check a cleanup makes before it drops a reservation.
type afterActiveRunGet struct {
	dispatch.ActiveDistributedRunStore
	hook func()
}

func (a *afterActiveRunGet) Get(ctx context.Context, attemptKey string) (*dispatch.ActiveDistributedRun, error) {
	run, err := a.ActiveDistributedRunStore.Get(ctx, attemptKey)
	if a.hook != nil {
		hook := a.hook
		a.hook = nil
		hook()
	}
	return run, err
}

// newHookedAdmissionStore returns a store on a collection that runs a hook
// before it lists the claims, and an active-run store that runs one after a
// lookup.
func newHookedAdmissionStore(t *testing.T) (*store.DispatchTaskStore, *beforeClaimsList, *afterActiveRunGet) {
	t.Helper()
	backend := testutil.NewMemoryBackend()
	col := &beforeClaimsList{Collection: backend.Collection("dispatch_tasks")}
	active := &afterActiveRunGet{ActiveDistributedRunStore: store.NewActiveDistributedRunStore(backend.Collection("active_runs"))}
	s := store.NewDispatchTaskStore(col,
		store.WithDispatchAdmissionLiveness(store.NewDAGRunLeaseStore(backend.Collection("dag_run_leases")), active),
	)
	return s, col, active
}

// staleRequest is a request whose cleanup finds reservations older than 25ms
// stale.
func staleRequest(attemptKey, attemptID string) dispatch.DispatchAdmissionRequest {
	req := dispatchAdmissionRequest("queue-a", attemptKey, attemptID, 1)
	req.StaleThreshold = 25 * time.Millisecond
	return req
}

// reserveStale reserves the one slot of queue-a and waits until the
// reservation is stale.
func reserveStale(t *testing.T, s *store.DispatchTaskStore, req dispatch.DispatchAdmissionRequest) admissionReserveResult {
	t.Helper()
	result := reserveAdmission(context.Background(), s, req)
	require.NoError(t, result.err)
	require.True(t, result.decision.Reserved)
	time.Sleep(50 * time.Millisecond)
	return result
}

// A claimed task that returns to the queue while a cleanup reads the claims
// keeps its reservation: the cleanup misses it among the claims, as it is
// gone there, but finds it queued again, so the queue stays full.
func TestDispatchAdmissionStore_CleanupKeepsTaskRequeuedDuringRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	req := staleRequest("attempt-key-a", "attempt-a")
	result := reserveStale(t, s, req)
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: result.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a", ClaimTimeout: time.Minute})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	time.Sleep(50 * time.Millisecond)

	col.hook = func() { require.NoError(t, s.ReleaseClaim(ctx, claimed.ClaimToken)) }
	next := reserveAdmission(ctx, s, staleRequest("attempt-key-b", "attempt-b"))
	require.NoError(t, next.err)
	assert.False(t, next.decision.Reserved, "the requeued task lost its slot")
}

// A cleanup that finds a reservation stale drops its slot only while the
// slot is still that reservation's: another dispatch that took the freed
// slot meanwhile, through another cleanup, keeps it.
func TestDispatchAdmissionStore_CleanupKeepsSlotTakenMeanwhile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	reserveStale(t, s, staleRequest("attempt-key-stale", "attempt-stale"))

	var taken admissionReserveResult
	col.hook = func() { taken = reserveAdmission(ctx, s, staleRequest("attempt-key-next", "attempt-next")) }
	last := reserveAdmission(ctx, s, staleRequest("attempt-key-last", "attempt-last"))
	require.NoError(t, taken.err)
	require.True(t, taken.decision.Reserved)
	require.NoError(t, last.err)
	assert.False(t, last.decision.Reserved, "the slot taken meanwhile was erased")
}

// A retry that reserves the same attempt again, while a cleanup weighs the
// attempt's stale reservation, keeps its reservation and binds.
func TestDispatchAdmissionStore_CleanupKeepsRetriedAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, col, _ := newHookedAdmissionStore(t)
	req := staleRequest("attempt-key-a", "attempt-a")
	reserveStale(t, s, req)

	var retry admissionReserveResult
	col.hook = func() { retry = reserveAdmission(ctx, s, req) }
	_ = reserveAdmission(ctx, s, staleRequest("attempt-key-b", "attempt-b"))
	require.NoError(t, retry.err)
	require.True(t, retry.decision.Reserved)
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: retry.decision.ReservationToken,
		Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
	}))
}

// A reservation that its dispatch binds after a cleanup's last check finds
// no task keeps its slot: the cleanup drops the attempt only as it read it.
func TestDispatchAdmissionStore_CleanupKeepsReservationBoundMeanwhile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s, _, active := newHookedAdmissionStore(t)
	req := staleRequest("attempt-key-a", "attempt-a")
	result := reserveStale(t, s, req)

	// The store's own threshold is longer than the request's, so the bind
	// takes the reservation the cleanup finds stale.
	active.hook = func() {
		require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
			ReservationToken: result.decision.ReservationToken,
			Task:             dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID),
		}))
	}
	next := reserveAdmission(ctx, s, staleRequest("attempt-key-b", "attempt-b"))
	require.NoError(t, next.err)
	assert.False(t, next.decision.Reserved, "the bound reservation lost its slot")
}

// Another namespace's tasks and leases do not fill a queue of the same name.
func TestDispatchAdmissionStore_ReserveKeepsNamespacesApart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	weather := dispatch.NamespaceScope{ID: "weather"}
	task := dispatchAdmissionTask("queue-a", "weather-pending", "weather-pending")
	task.Namespace = weather
	require.NoError(t, stores.first.Enqueue(ctx, task))
	now := time.Now().UTC().UnixMilli()
	require.NoError(t, stores.leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "weather-lease", DAGRun: ir.NewDAGRunRef("dag-a", "run-weather"), AttemptID: "weather-lease",
		QueueName: "queue-a", WorkerID: "worker-a", ClaimedAt: now, LastHeartbeatAt: now, Namespace: weather,
	}))

	result := reserveAdmission(ctx, stores.first, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1))
	require.NoError(t, result.err)
	assert.True(t, result.decision.Reserved)
}

// Two namespaces' queues of the same name each have their own capacity: the
// tasks, leases, and reservations of one namespace's queue leave the other's
// free, and a reservation binds only a task of its own namespace.
func TestDispatchAdmissionStore_KeepsNamespaceQueuesApart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores := newDispatchAdmissionTestStores(t)
	s := stores.first
	weather := dispatch.NamespaceScope{ID: "weather"}
	require.NoError(t, s.Enqueue(ctx, dispatchAdmissionTask("queue-a", "default-pending", "default-pending")))
	require.NoError(t, stores.leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "default-lease",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-default-lease"),
		Root:            ir.NewDAGRunRef("dag-a", "run-default-lease"),
		AttemptID:       "default-lease",
		QueueName:       "queue-a",
		WorkerID:        "worker-a",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	full := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "default-new", "default-new", 2))
	require.NoError(t, full.err)
	require.False(t, full.decision.Reserved, "the default namespace's queue is full")

	req := dispatchAdmissionRequest("queue-a", "weather-a", "weather-a", 1)
	req.Namespace = weather
	first := reserveAdmission(ctx, s, req)
	require.NoError(t, first.err)
	require.True(t, first.decision.Reserved, "weather's queue of the same name is empty")

	second := dispatchAdmissionRequest("queue-a", "weather-b", "weather-b", 1)
	second.Namespace = weather
	result := reserveAdmission(ctx, s, second)
	require.NoError(t, result.err)
	assert.False(t, result.decision.Reserved, "weather's queue holds its one slot")

	task := dispatchAdmissionTask("queue-a", req.AttemptKey, req.AttemptID)
	require.ErrorIs(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: first.decision.ReservationToken, Task: task,
	}), dispatch.ErrDispatchAdmissionConflict, "a default-namespace task binds weather's reservation")
	task.Namespace = weather
	require.NoError(t, s.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: first.decision.ReservationToken, Task: task,
	}))

	count, err := s.CountOutstandingByQueue(ctx, weather, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	count, err = s.CountOutstandingByQueue(ctx, dispatch.NamespaceScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// newFileAdmissionStores returns stores that keep their dispatch records as
// files, and a function that overwrites the one admission record of a kind.
func newFileAdmissionStores(t *testing.T) (dispatchAdmissionTestStores, func(kind, content string)) {
	t.Helper()
	dir := t.TempDir()
	return dispatchAdmissionTestStoresOn(file.NewCollection(dir)), func(kind, content string) {
		t.Helper()
		var paths []string
		require.NoError(t, filepath.WalkDir(filepath.Join(dir, "admissions", kind), func(path string, _ fs.DirEntry, err error) error {
			if filepath.Ext(path) == ".json" {
				paths = append(paths, path)
			}
			return err
		}))
		require.Len(t, paths, 1)
		require.NoError(t, os.WriteFile(paths[0], []byte(content), 0o600))
	}
}

var corruptAdmissionRecords = []struct{ name, kind, content string }{
	{name: "AttemptNotJSON", kind: "attempts", content: "{"},
	{name: "AttemptWrongShape", kind: "attempts", content: "[]"},
	{name: "SlotNotJSON", kind: "slots", content: "{"},
	{name: "SlotWrongShape", kind: "slots", content: "[]"},
}

// An attempt or slot record that cannot be read stops no other queue. Its own
// queue counts the run behind it until that run is finalized.
func TestDispatchAdmissionStore_CorruptRecordStopsNoOtherQueue(t *testing.T) {
	t.Parallel()

	for _, tt := range corruptAdmissionRecords {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			stores, overwrite := newFileAdmissionStores(t)
			s := stores.first
			run := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 1))
			require.NoError(t, run.err)
			require.True(t, run.decision.Reserved)
			overwrite(tt.kind, tt.content)

			other := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-b", "attempt-key-b", "attempt-b", 1))
			require.NoError(t, other.err)
			assert.True(t, other.decision.Reserved)

			own := reserveAdmission(ctx, s, dispatchAdmissionRequest("queue-a", "attempt-key-c", "attempt-c", 1))
			require.NoError(t, own.err)
			assert.False(t, own.decision.Reserved, "the run lost its slot")

			require.NoError(t, s.FinalizeAdmissionAttempt(ctx, "attempt-key-a"))
			time.Sleep(50 * time.Millisecond)
			next := reserveAdmission(ctx, s, staleRequest("attempt-key-c", "attempt-c"))
			require.NoError(t, next.err)
			assert.True(t, next.decision.Reserved, "the finalized run kept its slot")
		})
	}
}

// However old it is, a slot stays taken while its attempt cannot be read, as
// the run may still be going. A stale attempt that can be read frees its slot,
// readable or not.
func TestDispatchAdmissionStore_CleanupWithCorruptRecord(t *testing.T) {
	t.Parallel()

	for _, tt := range corruptAdmissionRecords {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stores, overwrite := newFileAdmissionStores(t)
			reserveStale(t, stores.first, staleRequest("attempt-key-a", "attempt-a"))
			overwrite(tt.kind, tt.content)

			next := reserveAdmission(context.Background(), stores.first, staleRequest("attempt-key-b", "attempt-b"))
			require.NoError(t, next.err)
			assert.Equal(t, tt.kind == "slots", next.decision.Reserved)
		})
	}
}

// A run whose attempt cannot be read counts once, by its slot, and not again
// by its lease.
func TestDispatchAdmissionStore_CorruptAttemptCountsOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores, overwrite := newFileAdmissionStores(t)
	run := reserveAdmission(ctx, stores.first, dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 2))
	require.NoError(t, run.err)
	require.True(t, run.decision.Reserved)
	require.NoError(t, stores.leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-a",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-attempt-a"),
		AttemptID:       "attempt-a",
		QueueName:       "queue-a",
		WorkerID:        "worker-a",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	overwrite("attempts", "{")

	next := reserveAdmission(ctx, stores.first, dispatchAdmissionRequest("queue-a", "attempt-key-b", "attempt-b", 2))
	require.NoError(t, next.err)
	assert.True(t, next.decision.Reserved)
}

// Finalizing an attempt that cannot be read leaves its token behind. That
// token does not release a later reservation of the same attempt.
func TestDispatchAdmissionStore_OldTokenKeepsNewReservation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stores, overwrite := newFileAdmissionStores(t)
	s := stores.first
	req := dispatchAdmissionRequest("queue-a", "attempt-key-a", "attempt-a", 2)
	first := reserveAdmission(ctx, s, req)
	require.NoError(t, first.err)
	require.True(t, first.decision.Reserved)
	overwrite("attempts", "{")
	require.NoError(t, s.FinalizeAdmissionAttempt(ctx, "attempt-key-a"))

	second := reserveAdmission(ctx, s, req)
	require.NoError(t, second.err)
	require.True(t, second.decision.Reserved)
	require.ErrorIs(t, s.ReleaseAdmissionToken(ctx, first.decision.ReservationToken), dispatch.ErrDispatchAdmissionConflict)
	require.NoError(t, s.ReleaseAdmissionToken(ctx, second.decision.ReservationToken), "the new reservation is gone")
}
