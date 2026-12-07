// Copyright (C) 2026 Yota Hamada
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

// While projects are on, a scheduler that cannot register does not start,
// since a project delete waits only for the processes it finds registered.
func TestStartNeedsRegistrationWithProjects(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc := newHASchedulerForTest(t, fixture, TestHooks{})
	sc.serviceRegistry = &unregistrable{}
	sc.units = &projectUnits{}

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

type switchableLock struct {
	scriptedLock
	lockErr error
}

func (l *switchableLock) TryLock() error                  { return l.lockErr }
func (l *switchableLock) Lock(context.Context) error      { return l.lockErr }
func (l *switchableLock) IsHeldByMe() bool                { return true }
func (l *switchableLock) ForceUnlock(context.Context) error { return nil }

// mutexSwitchableLock models dirlock.DirLock implementations that guard
// Heartbeat and Unlock with an internal mutex, so calling Unlock while
// Heartbeat is stalled reproduces a real shutdown deadlock.
type mutexSwitchableLock struct {
	switchableLock
	mu sync.Mutex
}

func (l *mutexSwitchableLock) Heartbeat(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.switchableLock.Heartbeat(ctx)
}

func (l *mutexSwitchableLock) Unlock() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.switchableLock.Unlock()
}

func (m *mockStateStore) saveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.saved)
}

// Losing the scheduler lock before Stop or cleanupFailedStartup flushes the
// planner must skip StateStore.Save so the superseded instance cannot overwrite
// watermarks written by the new active holder.
func TestFlushSkippedWhenLockLost(t *testing.T) {
	t.Parallel()

	t.Run("Stop", func(t *testing.T) {
		t.Parallel()

		fixture := newHASchedulerFixture(t)
		standbyState := newMockState(time.Now().Truncate(time.Minute))
		store := &mockStateStore{state: standbyState}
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

		var lockLost atomic.Bool
		lock := &switchableLock{
			scriptedLock: scriptedLock{
				heartbeat: func(int32) error {
					if lockLost.Load() {
						return dirlock.ErrLockNotHeld
					}
					return nil
				},
			},
		}
		sc.dirLock = lock

		errCh := startSchedulerForTest(t, sc, context.Background())
		sc.planner.Advance(time.Now().Truncate(time.Minute))
		savesBefore := store.saveCount()

		lockLost.Store(true)
		sc.Stop(context.Background())

		select {
		case err := <-errCh:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Start did not return after Stop")
		}
		require.Zero(t, lock.unlocks.Load(), "Stop must leave standby lock untouched when lock is lost before flush")
		require.Equal(t, savesBefore, store.saveCount(), "Stop must skip watermark flush after lock loss")
	})

	t.Run("CleanupFailedStartup", func(t *testing.T) {
		t.Parallel()

		fixture := newHASchedulerFixture(t)
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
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

		var lockLost atomic.Bool
		lock := &switchableLock{
			scriptedLock: scriptedLock{
				heartbeat: func(int32) error {
					if lockLost.Load() {
						return dirlock.ErrLockNotHeld
					}
					return nil
				},
			},
		}
		sc.dirLock = lock
		lease, err := startLockLease(context.Background(), lock, testLeaseStale)
		require.NoError(t, err)
		sc.lock.Lock()
		sc.lease = lease
		sc.lock.Unlock()

		require.NoError(t, sc.planner.Init(context.Background(), nil))
		sc.planner.Advance(time.Now().Truncate(time.Minute))
		savesBefore := store.saveCount()

		lockLost.Store(true)
		sc.cleanupFailedStartup(startupState{plannerStarted: true})
		require.Equal(t, savesBefore, store.saveCount(), "cleanupFailedStartup must skip flush after lock loss")
	})

	t.Run("Init", func(t *testing.T) {
		t.Parallel()

		fixture := newHASchedulerFixture(t)
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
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

		// Beat 1 confirms the lock during startLockLease; beat 2 simulates
		// losing ownership right before planner.Init flushes watermarks.
		lock := &switchableLock{
			scriptedLock: scriptedLock{
				heartbeat: func(beat int32) error {
					if beat >= 2 {
						return dirlock.ErrLockNotHeld
					}
					return nil
				},
			},
		}
		sc.dirLock = lock

		require.ErrorIs(t, sc.Start(context.Background()), ErrLockLost)
		require.Zero(t, lock.unlocks.Load(), "Init lock loss must leave standby lock untouched")
		require.Zero(t, store.saveCount(), "Init must skip watermark flush after lock loss")
	})
}

func TestFlushSkippedWhenHeartbeatHangs(t *testing.T) {
	t.Parallel()

	t.Run("Stop", func(t *testing.T) {
		t.Parallel()

		fixture := newHASchedulerFixture(t)
		fixture.cfg.Scheduler.LockStaleThreshold = 800 * time.Millisecond
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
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

		var hang atomic.Bool
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		lock := &mutexSwitchableLock{
			switchableLock: switchableLock{
				scriptedLock: scriptedLock{
					heartbeat: func(int32) error {
						if hang.Load() {
							<-release
						}
						return nil
					},
				},
			},
		}
		sc.dirLock = lock

		errCh := startSchedulerForTest(t, sc, context.Background())
		sc.planner.Advance(time.Now().Truncate(time.Minute))
		savesBefore := store.saveCount()

		hang.Store(true)
		stopCtx, cancelStop := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancelStop()

		done := make(chan struct{})
		go func() {
			defer close(done)
			sc.Stop(stopCtx)
		}()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			require.FailNow(t, "Stop hung waiting for stalled Heartbeat")
		}
		select {
		case err := <-errCh:
			if err != nil {
				require.ErrorIs(t, err, ErrLockLost)
			}
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Start did not return after Stop")
		}
		require.Equal(t, savesBefore, store.saveCount(), "Stop must skip flush when lease renewal times out")
		require.Zero(t, lock.unlocks.Load(), "Stop must skip Unlock while Heartbeat may hold lock mutex")
	})

	t.Run("SelfFence", func(t *testing.T) {
		t.Parallel()

		fixture := newHASchedulerFixture(t)
		store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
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

		var hang atomic.Bool
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		lock := &mutexSwitchableLock{
			switchableLock: switchableLock{
				scriptedLock: scriptedLock{
					heartbeat: func(int32) error {
						if hang.Load() {
							<-release
						}
						return nil
					},
				},
			},
		}
		sc.dirLock = lock

		errCh := startSchedulerForTest(t, sc, context.Background())
		sc.planner.Advance(time.Now().Truncate(time.Minute))
		savesBefore := store.saveCount()

		hang.Store(true)
		done := make(chan struct{})
		go func() {
			defer close(done)
			sc.selfFence(context.Background(), errors.New("lease lost"))
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			require.FailNow(t, "selfFence hung in renewNow despite lock already lost")
		}
		select {
		case err := <-errCh:
			require.ErrorIs(t, err, ErrLockLost)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Start did not return after selfFence")
		}
		require.Equal(t, savesBefore, store.saveCount(), "selfFence must skip watermark flush during Stop")
		require.Zero(t, lock.unlocks.Load(), "selfFence must leave lock untouched during shutdown")
	})
}

// TickPlanner Init and Stop respect BeforeFlush so callers can fence state
// writes cleanly when a lease check fails.
func TestTickPlannerBeforeFlush(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "guarded", Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
	store := &mockStateStore{state: newMockState(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))}
	allowFlush := false
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:  store,
		BeforeFlush: func(context.Context) bool { return allowFlush },
		Clock:       func() time.Time { return time.Date(2026, 12, 7, 10, 1, 0, 0, time.UTC) },
	})

	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	require.Zero(t, store.saveCount(), "Init must skip flush when BeforeFlush returns false")

	tp.Advance(time.Date(2026, 12, 7, 10, 1, 0, 0, time.UTC))
	tp.Stop(context.Background())
	require.Zero(t, store.saveCount(), "Stop must skip flush when BeforeFlush returns false")

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	allowFlush = true
	require.NoError(t, tp.Init(canceledCtx, testDAGEntries(dag)))
	require.Zero(t, store.saveCount(), "Init must skip flush when context is already canceled")

	allowFlush = true
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	require.Equal(t, 1, store.saveCount(), "Init must flush once BeforeFlush allows it")
}

func TestLeaseRenewNowHangsReturnsDeadlineExceeded(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	lock := &scriptedLock{
		heartbeat: func(int32) error {
			<-release
			return nil
		},
	}
	lease := newLockLease(lock, 80*time.Millisecond, time.Now())
	started := time.Now()
	err := lease.renewNow(context.Background())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), time.Second, "renewNow must bound hung Heartbeat by lease budget")
}

// lockLease.run must observe expiry extensions from synchronous renewNow calls so
// transient background heartbeat failures do not trigger a false deadline fence.
func TestLeaseDeadlineObservesRenewNow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var allowNext atomic.Bool
		lock := &scriptedLock{
			heartbeat: func(int32) error {
				if allowNext.CompareAndSwap(true, false) {
					return nil
				}
				return errors.New("transient io error")
			},
		}
		lease := newLockLease(lock, testLeaseStale, time.Now())
		result, stop := runLease(t, lease)
		defer stop()

		// Advance past two failed scheduled beats, then extend the shared lease
		// via renewNow before the initial budget (1.5s) expires.
		<-time.After(1100 * time.Millisecond)
		allowNext.Store(true)
		require.NoError(t, lease.renewNow(context.Background()))

		// Advance past the original 1.5s deadline; run should observe the
		// renewed expiry (~2.6s) and keep holding the lease.
		select {
		case err := <-result:
			t.Fatalf("lease ended at stale deadline despite renewNow: %v", err)
		case <-time.After(600 * time.Millisecond):
		}
		require.False(t, lease.expired())

		// Let the renewed deadline lapse with failing heartbeats; run should now fence.
		select {
		case err := <-result:
			require.ErrorContains(t, err, "scheduler lock was not renewed")
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("lease did not expire after renewed deadline elapsed")
		}
	})
}

func TestRenewLeaseBeforeFlushSkipsWhenLockLostAfterNilHeartbeat(t *testing.T) {
	t.Parallel()

	fixture := newHASchedulerFixture(t)
	sc, err := NewWithHooksForTest(fixture.cfg, Dependencies{
		EntryReader:         &staticEntryReader{},
		DAGRunManager:       fixture.dagRunMgr,
		DAGRepository:       fixture.dagRepository,
		DAGRunRepository:    fixture.dagRunRepository,
		QueueStore:          fixture.queueStore,
		ProcRepository:      fixture.procRepository,
		SchedulerStateStore: &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))},
	}, TestHooks{})
	require.NoError(t, err)

	lock := &switchableLock{
		scriptedLock: scriptedLock{
			heartbeat: func(beat int32) error {
				if beat >= 2 {
					lost := ErrLockLost
					sc.lockLost.Store(&lost)
				}
				return nil
			},
		},
	}
	sc.dirLock = lock
	lease, err := startLockLease(context.Background(), lock, testLeaseStale)
	require.NoError(t, err)
	sc.lock.Lock()
	sc.lease = lease
	sc.lock.Unlock()
	sc.lockHeld.Store(true)

	require.False(t, sc.renewLeaseBeforeFlush(context.Background()))
	require.False(t, sc.lockHeld.Load(), "recorded lock loss must clear lockHeld even when Heartbeat returned nil")
}
