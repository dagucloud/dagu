// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/stretchr/testify/require"
)

const (
	testLeaseStale = 2 * time.Second
	// testLeaseRetry is the renewal interval a lease with testLeaseStale uses.
	testLeaseRetry = testLeaseStale / 4
)

type scriptedLock struct {
	dirlock.DirLock
	beats     atomic.Int32
	unlocks   atomic.Int32
	heartbeat func(beat int32) error
}

func (l *scriptedLock) Heartbeat(context.Context) error {
	return l.heartbeat(l.beats.Add(1))
}

func (l *scriptedLock) Unlock() error {
	l.unlocks.Add(1)
	return nil
}

func runLease(t *testing.T, lease *lockLease) (<-chan error, func()) {
	t.Helper()
	done := make(chan any)
	result := make(chan error, 1)
	go func() {
		result <- lease.run(context.Background(), done)
	}()
	return result, func() { close(done) }
}

func TestLeaseInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		stale        time.Duration
		wantInterval time.Duration
	}{
		{name: "default", stale: 30 * time.Second, wantInterval: 7 * time.Second},
		{name: "short", stale: 4 * time.Second, wantInterval: time.Second},
		{name: "unset", stale: 0, wantInterval: 7 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lease := newLockLease(&scriptedLock{}, tt.stale, time.Now())
			require.Equal(t, tt.wantInterval, lease.interval)
		})
	}
}

// A renewal that fails for a moment must not end the lease while time remains.
func TestLeaseTransient(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		lock := &scriptedLock{heartbeat: func(beat int32) error {
			if beat == 1 {
				return errors.New("input/output error")
			}
			return nil
		}}
		lease := newLockLease(lock, testLeaseStale, time.Now())
		result, stop := runLease(t, lease)

		select {
		case err := <-result:
			t.Fatalf("lease ended on a transient error: %v", err)
		case <-time.After(2 * testLeaseStale):
		}
		require.False(t, lease.expired())

		stop()
		require.NoError(t, <-result)
	})
}

// A renewal stuck on storage must end the lease before a standby can take over.
func TestLeaseHang(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		lock := &scriptedLock{heartbeat: func(int32) error {
			<-release
			return nil
		}}
		lease := newLockLease(lock, testLeaseStale, time.Now())
		started := time.Now()
		result, _ := runLease(t, lease)

		select {
		case err := <-result:
			require.Error(t, err)
			require.Less(t, time.Since(started), testLeaseStale, "the lease must end before the lock goes stale")
		case <-time.After(5 * testLeaseStale):
			t.Fatal("lease did not end while the renewal hung")
		}
		require.True(t, lease.expired())
		require.EqualValues(t, 1, lock.beats.Load(), "a hung renewal must not start another")
	})
}

func TestLeaseLost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		lock := &scriptedLock{heartbeat: func(int32) error {
			return dirlock.ErrLockNotHeld
		}}
		lease := newLockLease(lock, testLeaseStale, time.Now())
		started := time.Now()
		result, _ := runLease(t, lease)

		err := <-result
		require.ErrorIs(t, err, dirlock.ErrLockNotHeld)
		require.Less(t, time.Since(started), lease.budget, "losing the lock ends the lease at once")
	})
}

// The lease starts when the renewal that confirms the lock starts. A renewal
// stuck on storage must fail startup before a standby can take over, without
// waiting for the renewal to return, and release the lock once it does.
func TestLeaseStartHang(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		lock := &scriptedLock{heartbeat: func(int32) error {
			<-release
			return nil
		}}
		started := time.Now()
		_, err := startLockLease(context.Background(), lock, testLeaseStale)
		require.Error(t, err)
		require.Less(t, time.Since(started), testLeaseStale, "startup must fail before the lock goes stale")

		close(release)
		synctest.Wait()
		require.EqualValues(t, 1, lock.unlocks.Load(), "the lock must be released once the renewal returns")
	})
}

// A startup renewal that fails for a moment must be retried rather than end
// startup, as a renewal after startup is.
func TestLeaseStartRetry(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		lock := &scriptedLock{heartbeat: func(beat int32) error {
			if beat == 1 {
				return errors.New("input/output error")
			}
			return nil
		}}
		lease, err := startLockLease(context.Background(), lock, testLeaseStale)
		require.NoError(t, err)
		require.False(t, lease.expired())
		require.EqualValues(t, 2, lock.beats.Load())
		require.Zero(t, lock.unlocks.Load())
	})
}

// A startup renewal that finds the lock taken over must fail at once.
func TestLeaseStartLost(t *testing.T) {
	t.Parallel()

	lock := &scriptedLock{heartbeat: func(int32) error {
		return dirlock.ErrLockNotHeld
	}}
	started := time.Now()
	_, err := startLockLease(context.Background(), lock, testLeaseStale)
	require.ErrorIs(t, err, dirlock.ErrLockNotHeld)
	require.EqualValues(t, 1, lock.beats.Load(), "a lost lock must not be renewed again")
	require.Less(t, time.Since(started), testLeaseRetry, "losing the lock must not wait for a retry")
}

// Stopping while a startup renewal waits to retry must end startup at once and
// release the lock.
func TestLeaseStartCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lock := &scriptedLock{heartbeat: func(int32) error {
		cancel()
		return errors.New("input/output error")
	}}
	started := time.Now()
	_, err := startLockLease(ctx, lock, testLeaseStale)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 1, lock.beats.Load())
	require.EqualValues(t, 1, lock.unlocks.Load())
	require.Less(t, time.Since(started), testLeaseRetry, "stopping must not wait for a retry")
}

// stallingLock stalls once acquiring has taken the lock, as a process paused
// at that moment does.
type stallingLock struct {
	dirlock.DirLock
	stall func()
}

func (l *stallingLock) Lock(ctx context.Context) error {
	if err := l.DirLock.Lock(ctx); err != nil {
		return err
	}
	l.stall()
	return nil
}

type statusRecorder struct {
	serviceregistry.ServiceRegistry
	mu       sync.Mutex
	statuses []serviceregistry.ServiceStatus
}

func (*statusRecorder) Register(context.Context, serviceregistry.ServiceName, serviceregistry.HostInfo) error {
	return nil
}

func (*statusRecorder) Unregister(context.Context) {}

func (r *statusRecorder) UpdateStatus(_ context.Context, _ serviceregistry.ServiceName, status serviceregistry.ServiceStatus) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses = append(r.statuses, status)
	return nil
}

func (r *statusRecorder) reported() []serviceregistry.ServiceStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statuses)
}

// A standby can take the lock over while acquiring it stalls. The scheduler
// that stalled must find that out before it reports itself active.
func TestLeaseTakenOverDuringAcquire(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc := newHASchedulerForTest(t, fixture, TestHooks{})
	registry := &statusRecorder{}
	sc.serviceRegistry = registry

	lockDir := filepath.Join(persisfile.SchedulerProcessDir(fixture.cfg.Paths), "locks")
	standby := dirlock.New(lockDir, &dirlock.LockOptions{
		StaleThreshold:   50 * time.Millisecond,
		RetryInterval:    10 * time.Millisecond,
		ObserveHeartbeat: true,
	})
	sc.dirLock = &stallingLock{DirLock: sc.dirLock, stall: func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, standby.Lock(ctx))
	}}

	require.ErrorIs(t, sc.Start(context.Background()), ErrLockLost)
	require.NotContains(t, registry.reported(), serviceregistry.ServiceStatusActive)
	require.True(t, standby.IsHeldByMe(), "the stalled scheduler must leave the new holder's lock in place")
	require.NoError(t, standby.Unlock())
}

type stuckEntryReader struct {
	staticEntryReader
	release chan struct{}
}

func (r *stuckEntryReader) Stop() { <-r.release }

// A stop that hangs on storage must not leave a process running with no lock.
func TestFenceWatchdog(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc := newHASchedulerForTest(t, fixture, TestHooks{})

	reader := &stuckEntryReader{release: make(chan struct{})}
	defer close(reader.release)
	sc.entryReader = reader
	sc.fenceExitAfter = 20 * time.Millisecond
	exited := make(chan error, 1)
	sc.fenceExit = func(cause error) { exited <- cause }

	go sc.selfFence(context.Background(), errors.New("lease ran out"))

	select {
	case cause := <-exited:
		require.ErrorIs(t, cause, ErrLockLost)
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not end the process")
	}
}

// Stop can return while Start still waits on a loop blocked on the same
// storage, so the watchdog must outlive Stop.
func TestFenceWatchdogOutlivesStop(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc := newHASchedulerForTest(t, fixture, TestHooks{})

	release := make(chan struct{})
	close(release)
	sc.entryReader = &stuckEntryReader{release: release}
	sc.fenceExitAfter = 200 * time.Millisecond
	exited := make(chan error, 1)
	sc.fenceExit = func(cause error) { exited <- cause }

	sc.selfFence(context.Background(), errors.New("lease ran out"))

	select {
	case cause := <-exited:
		require.ErrorIs(t, cause, ErrLockLost)
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog stopped with Stop")
	}
}

// Once Start has returned, the process is free to carry on.
func TestFenceWatchdogDisarm(t *testing.T) {
	t.Parallel()

	var exits atomic.Int32
	sc := &Scheduler{fenceExitAfter: 10 * time.Millisecond, fenceExit: func(error) { exits.Add(1) }}

	sc.armFenceWatchdog(ErrLockLost)
	sc.disarmFenceWatchdog()
	sc.armFenceWatchdog(ErrLockLost)

	time.Sleep(100 * time.Millisecond)
	require.Zero(t, exits.Load())
}

type unregistrable struct {
	statusRecorder
}

func (*unregistrable) Register(context.Context, serviceregistry.ServiceName, serviceregistry.HostInfo) error {
	return errors.New("service registry is read-only")
}

// A scheduler that runs namespace units and cannot register does not start,
// since a namespace delete waits only for the processes it finds registered.
func TestStartNeedsRegistrationWithNamespaces(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc := newHASchedulerForTest(t, fixture, TestHooks{})
	sc.serviceRegistry = &unregistrable{}
	sc.units = &namespaceUnits{}

	require.ErrorContains(t, sc.Start(context.Background()), "read-only")
}

// A scheduler that Stop ends while startup loads its entry reader, in Init
// or in Entries, neither of which always ends when its context does, saves
// no watermark state once the load returns: a standby may hold the lock by
// then, and the stale DAG list would prune the watermarks it saved.
func TestStopDuringReaderLoadSavesNoState(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		entries bool
	}{
		{name: "Init"},
		{name: "Entries", entries: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fixture := newHASchedulerFixture(t)
			reader := &heldLoadReader{entries: tc.entries, holding: make(chan struct{}), release: make(chan struct{})}
			// The watermark of a DAG the stopped scheduler's reader has not seen.
			state := newMockState(time.Now().Truncate(time.Minute))
			state.DAGs["added"] = schedulerstate.DAGWatermark{}
			store := &mockStateStore{state: state}
			sc, err := NewWithHooksForTest(fixture.cfg, Dependencies{
				EntryReader:         reader,
				DAGRunManager:       fixture.dagRunMgr,
				DAGRepository:       fixture.dagRepository,
				DAGRunRepository:    fixture.dagRunRepository,
				QueueStore:          fixture.queueStore,
				ProcRepository:      fixture.procRepository,
				SchedulerStateStore: store,
			}, TestHooks{})
			require.NoError(t, err)
			sc.healthServer = newHealthServerWithAddr("127.0.0.1:0")

			errCh := make(chan error, 1)
			go func() { errCh <- sc.Start(context.Background()) }()
			select {
			case <-reader.holding:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "startup did not load the entry reader")
			}
			sc.Stop(context.Background())
			close(reader.release)

			select {
			case err := <-errCh:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				require.FailNow(t, "Start did not return after Stop")
			}
			require.Nil(t, store.lastSaved(), "a stopped scheduler saved watermark state")
		})
	}
}

// heldLoadReader holds its first Init, or its first Entries when entries is
// set, until release closes. It has no entries.
type heldLoadReader struct {
	staticEntryReader
	entries bool
	holding chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *heldLoadReader) Init(context.Context) error {
	if !r.entries {
		r.hold()
	}
	return nil
}

func (r *heldLoadReader) Entries() []DAGEntry {
	if r.entries {
		r.hold()
	}
	return nil
}

func (r *heldLoadReader) hold() {
	r.once.Do(func() {
		close(r.holding)
		<-r.release
	})
}

// heldLock is a scheduler lock whose renewals a test scripts. As the lock of
// dirlock does, it guards Heartbeat and Unlock with one mutex, so an Unlock
// during a renewal that hangs waits for it.
type heldLock struct {
	scriptedLock
	mu sync.Mutex
}

func (l *heldLock) Lock(context.Context) error { return nil }

func (l *heldLock) Heartbeat(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.scriptedLock.Heartbeat(ctx)
}

func (l *heldLock) Unlock() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.scriptedLock.Unlock()
}

// newLockedScheduler returns a scheduler that takes lock as its scheduler
// lock and saves its planner state to store.
func newLockedScheduler(t *testing.T, lock dirlock.DirLock, store *mockStateStore) *Scheduler {
	t.Helper()
	fixture := newHASchedulerFixture(t)
	fixture.cfg.Scheduler.LockStaleThreshold = testLeaseStale
	sc, err := NewWithHooksForTest(fixture.cfg, Dependencies{
		EntryReader:         &staticEntryReader{},
		DAGRunManager:       fixture.dagRunMgr,
		DAGRepository:       fixture.dagRepository,
		DAGRunRepository:    fixture.dagRunRepository,
		QueueStore:          fixture.queueStore,
		ProcRepository:      fixture.procRepository,
		SchedulerStateStore: store,
	}, TestHooks{})
	require.NoError(t, err)
	sc.healthServer = newHealthServerWithAddr("127.0.0.1:0")
	sc.dirLock = lock
	return sc
}

// nextTick is the tick after the one a test's state store starts with, so a
// planner advanced to it has state to save.
func nextTick() time.Time {
	return time.Now().Truncate(time.Minute).Add(time.Minute)
}

func startResult(t *testing.T, errCh <-chan error) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Start did not return")
		return nil
	}
}

// A scheduler renews its lock before the planner saves the state as it stops
// or starts. Once another instance holds the lock, it saves no state, which
// would overwrite what that instance saved, and leaves the lock alone.
func TestStateSavedOnlyWithLock(t *testing.T) {
	t.Parallel()

	// lostLock returns a lock whose renewals find it taken over once lost is set.
	lostLock := func(lost *atomic.Bool) *heldLock {
		return &heldLock{scriptedLock: scriptedLock{heartbeat: func(int32) error {
			if lost.Load() {
				return dirlock.ErrLockNotHeld
			}
			return nil
		}}}
	}

	for _, tc := range []struct {
		name string
		lost bool
	}{
		{name: "StopWithLock"},
		{name: "StopWithoutLock", lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var lost atomic.Bool
			lock := lostLock(&lost)
			store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
			sc := newLockedScheduler(t, lock, store)
			errCh := startSchedulerForTest(t, sc, context.Background())
			sc.planner.Advance(nextTick())
			saved := store.saveCount()

			lost.Store(tc.lost)
			sc.Stop(context.Background())

			// The stop was asked for, so Start reports no loss.
			require.NoError(t, startResult(t, errCh))
			if tc.lost {
				require.Equal(t, saved, store.saveCount(), "state saved without the lock")
				require.Zero(t, lock.unlocks.Load(), "the lock of another instance released")
				return
			}
			require.Equal(t, saved+1, store.saveCount(), "state not saved with the lock")
			require.EqualValues(t, 1, lock.unlocks.Load(), "the lock not released")
		})
	}

	t.Run("FailedStartup", func(t *testing.T) {
		t.Parallel()

		var lost atomic.Bool
		lock := lostLock(&lost)
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
		sc := newLockedScheduler(t, lock, store)
		lease, err := startLockLease(context.Background(), lock, testLeaseStale)
		require.NoError(t, err)
		sc.lease.Store(lease)
		require.NoError(t, sc.planner.Init(context.Background(), nil))
		sc.planner.Advance(nextTick())
		saved := store.saveCount()

		lost.Store(true)
		sc.cleanupFailedStartup(startupState{plannerStarted: true})

		require.Equal(t, saved, store.saveCount(), "state saved without the lock")
	})

	t.Run("Startup", func(t *testing.T) {
		t.Parallel()

		// The first renewal confirms the lock as it is acquired, and the
		// next finds it taken over.
		lock := &heldLock{scriptedLock: scriptedLock{heartbeat: func(beat int32) error {
			if beat > 1 {
				return dirlock.ErrLockNotHeld
			}
			return nil
		}}}
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
		sc := newLockedScheduler(t, lock, store)

		require.ErrorIs(t, sc.Start(context.Background()), ErrLockLost)
		require.Zero(t, store.saveCount(), "state saved without the lock")
		require.Zero(t, lock.unlocks.Load(), "the lock of another instance released")
	})
}

// A stop whose renewal hangs on stalled storage waits for it no longer than
// the lease lasts. It then saves no state and leaves the lock, whose release
// would wait for the renewal.
func TestStopWhileRenewalHangs(t *testing.T) {
	t.Parallel()

	var hang atomic.Bool
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	lock := &heldLock{scriptedLock: scriptedLock{heartbeat: func(int32) error {
		if hang.Load() {
			<-release
		}
		return nil
	}}}
	store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
	sc := newLockedScheduler(t, lock, store)
	errCh := startSchedulerForTest(t, sc, context.Background())
	sc.planner.Advance(nextTick())
	saved := store.saveCount()

	hang.Store(true)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		sc.Stop(context.Background())
	}()
	select {
	case <-stopped:
	case <-time.After(5 * testLeaseStale):
		require.FailNow(t, "Stop waited for the renewal that hangs")
	}

	// The lease runs out for the renewals of the running scheduler too,
	// which may fence it before the stop does.
	if err := startResult(t, errCh); err != nil {
		require.ErrorIs(t, err, ErrLockLost)
	}
	require.Equal(t, saved, store.saveCount(), "state saved without a renewed lock")
	require.Zero(t, lock.unlocks.Load(), "the release waited for the renewal")
}

// A scheduler that fenced itself saves no state as it stops, though its
// renewals succeed again: it no longer acts as the lock's holder.
func TestFencedSchedulerSavesNoState(t *testing.T) {
	t.Parallel()

	lock := &heldLock{scriptedLock: scriptedLock{heartbeat: func(int32) error { return nil }}}
	store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
	sc := newLockedScheduler(t, lock, store)
	errCh := startSchedulerForTest(t, sc, context.Background())
	sc.planner.Advance(nextTick())
	saved := store.saveCount()

	sc.selfFence(context.Background(), errors.New("lease ran out"))

	require.ErrorIs(t, startResult(t, errCh), ErrLockLost)
	require.Equal(t, saved, store.saveCount(), "state saved after the scheduler fenced itself")
	require.Zero(t, lock.unlocks.Load(), "the lock released after the scheduler fenced itself")
}

// The planner asks BeforeFlush before the saves of Init and Stop, and Init
// saves nothing under a context that has ended.
func TestTickPlannerBeforeFlush(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 10, 1, 0, 0, time.UTC)
	dag := &ir.DAG{Name: "guarded", Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
	store := &mockStateStore{state: newMockState(now.Add(-time.Minute))}
	allowed := false
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:  store,
		BeforeFlush: func(context.Context) bool { return allowed },
		Clock:       func() time.Time { return now },
	})

	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	require.Zero(t, store.saveCount(), "Init saved against BeforeFlush")

	tp.Advance(now)
	tp.Stop(context.Background())
	require.Zero(t, store.saveCount(), "Stop saved against BeforeFlush")

	allowed = true
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, tp.Init(ended, testDAGEntries(dag)))
	require.Zero(t, store.saveCount(), "Init saved under a context that has ended")

	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	require.Equal(t, 1, store.saveCount(), "Init did not save once allowed")
}

// renewNow renews the lease at once. It reports a lock that is lost and a
// lease that has run out, and waits for a renewal that hangs no longer than
// the lease lasts.
func TestLeaseRenewNow(t *testing.T) {
	t.Parallel()

	budget := testLeaseStale - testLeaseRetry
	failed := errors.New("transient io error")
	for _, tc := range []struct {
		name string
		// age is how long ago the lease was last renewed.
		age       time.Duration
		heartbeat error
		hangs     bool
		wantErr   string
	}{
		{name: "Renewed", age: budget + time.Second},
		{name: "Lost", heartbeat: dirlock.ErrLockNotHeld, wantErr: dirlock.ErrLockNotHeld.Error()},
		{name: "FailedWhileLeaseLasts", heartbeat: failed},
		{name: "FailedAfterLeaseRanOut", age: budget + time.Second, heartbeat: failed, wantErr: "was not renewed"},
		{name: "Hung", hangs: true, wantErr: "was not renewed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				defer close(release)
				lock := &scriptedLock{heartbeat: func(int32) error {
					if tc.hangs {
						<-release
					}
					return tc.heartbeat
				}}
				lease := newLockLease(lock, testLeaseStale, time.Now().Add(-tc.age))
				started := time.Now()

				err := lease.renewNow(context.Background())

				if tc.wantErr == "" {
					require.NoError(t, err)
					require.False(t, lease.expired())
					return
				}
				require.ErrorContains(t, err, tc.wantErr)
				if tc.hangs {
					require.Equal(t, budget, time.Since(started), "the wait for a renewal that hangs")
				}
			})
		})
	}
}

// contextLock is a lock whose renewal fails once its context has ended.
type contextLock struct {
	dirlock.DirLock
}

func (contextLock) Heartbeat(ctx context.Context) error { return ctx.Err() }

// A stopping scheduler renews under a context that has ended, which must
// not fail the renewal.
func TestLeaseRenewNowAfterContextEnds(t *testing.T) {
	t.Parallel()

	lease := newLockLease(contextLock{}, testLeaseStale, time.Now().Add(-testLeaseStale))
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	require.NoError(t, lease.renewNow(ended))
	require.False(t, lease.expired())
}

// run keeps a lease that renewNow renewed past the time the lease would
// have run out by run's own renewals, which fail.
func TestLeaseRunObservesRenewNow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var succeed atomic.Bool
		lock := &scriptedLock{heartbeat: func(int32) error {
			if succeed.CompareAndSwap(true, false) {
				return nil
			}
			return errors.New("transient io error")
		}}
		budget := testLeaseStale - testLeaseRetry
		lease := newLockLease(lock, testLeaseStale, time.Now())
		result, stop := runLease(t, lease)
		defer stop()

		// Renewed between two of run's renewals, before the lease runs out.
		time.Sleep(budget - testLeaseRetry/2)
		succeed.Store(true)
		require.NoError(t, lease.renewNow(context.Background()))
		renewed := time.Now()

		select {
		case err := <-result:
			require.ErrorContains(t, err, "was not renewed")
			require.Equal(t, budget, time.Since(renewed), "the lease lasts from the renewal of renewNow")
		case <-time.After(5 * testLeaseStale):
			require.FailNow(t, "the lease did not run out")
		}
	})
}
