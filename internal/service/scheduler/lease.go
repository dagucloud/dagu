// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

const (
	maxLockHeartbeatInterval  = 7 * time.Second
	defaultLockStaleThreshold = 30 * time.Second

	// defaultFenceExitAfter bounds how long a scheduler that lost its lock may
	// take to stop before the process is ended.
	defaultFenceExitAfter = 10 * time.Second
)

// ErrLockLost is returned by Start when the scheduler stopped because it could
// no longer hold the scheduler lock. The process should exit with a failure so
// that a supervisor restarts it.
var ErrLockLost = errors.New("scheduler lock lost")

func exitOnLostLock(cause error) {
	fmt.Fprintf(os.Stderr, "scheduler did not stop in time after losing its lock: %v\n", cause)
	os.Exit(1)
}

// selfFence stops a scheduler that can no longer act as active. Stop can block
// on the same storage that caused the loss, so a watchdog ends the process if
// it does not finish in time.
func (s *Scheduler) selfFence(ctx context.Context, cause error) {
	lost := s.abandonLock(cause)
	logger.Error(ctx, "Scheduler lock lost, self-fencing", tag.Error(cause))

	s.armFenceWatchdog(lost)
	s.Stop(ctx)
}

// abandonLock records that the scheduler can no longer hold its lock and
// returns the error Start then reports, which names the first cause
// recorded. It clears lockHeld, so releaseDirLock skips Unlock: a scheduler
// that lost ownership must not remove a replacement lock acquired by another
// process, and Unlock can block on the storage that caused the loss.
func (s *Scheduler) abandonLock(cause error) error {
	lost := fmt.Errorf("%w: %v", ErrLockLost, cause)
	if !s.lockLost.CompareAndSwap(nil, &lost) {
		lost = *s.lockLost.Load()
	}
	s.lockHeld.Store(false)
	return lost
}

// renewLeaseBeforeFlush renews the scheduler lock and reports whether the
// planner may save its state. The planner asks before the saves that can
// follow a stop, when nothing renews the lock any longer: another instance
// may hold the lock by then, and the save would overwrite the state that
// instance saved. A scheduler that finds its lock lost abandons it.
func (s *Scheduler) renewLeaseBeforeFlush(ctx context.Context) bool {
	if s.lockLostError() != nil {
		return false
	}
	lease := s.lease.Load()
	if lease == nil {
		return true
	}
	err := lease.renewNow(ctx)
	if err == nil {
		return true
	}
	logger.Warn(ctx, "Scheduler lock is not held, planner state is not saved", tag.Error(err))
	if s.stopping() {
		// The stop may have released the lock itself, so Start reports no
		// loss. A lock lost before the release is left unreleased.
		s.lockHeld.Store(false)
	} else {
		s.abandonLock(err)
	}
	return false
}

// armFenceWatchdog ends the process if Start has not returned in time. Stop can
// return while Start still waits on a loop blocked on the same storage.
func (s *Scheduler) armFenceWatchdog(lost error) {
	s.fenceMu.Lock()
	defer s.fenceMu.Unlock()
	if s.startReturned {
		return
	}
	s.fenceWatchdog = time.AfterFunc(s.fenceExitAfter, func() { s.fenceExit(lost) })
}

func (s *Scheduler) disarmFenceWatchdog() {
	s.fenceMu.Lock()
	defer s.fenceMu.Unlock()
	s.startReturned = true
	if s.fenceWatchdog != nil {
		s.fenceWatchdog.Stop()
	}
}

// lockLostError returns the reason Start must report a failure, if any.
func (s *Scheduler) lockLostError() error {
	if lost := s.lockLost.Load(); lost != nil {
		return *lost
	}
	return nil
}

// lockOwnerLostError returns the loss of the lock the scheduler runs under,
// if any: its own lock, or for a unit the lock of the scheduler it runs in.
func (s *Scheduler) lockOwnerLostError() error {
	if s.lockOwnerLost != nil {
		return s.lockOwnerLost()
	}
	return s.lockLostError()
}

// lockLease keeps the scheduler lock renewed and tracks how long the instance
// may keep acting as active.
//
// A standby can take the lock once a renewal is older than the stale threshold.
// The lease ends one heartbeat interval before that, so an instance that cannot
// reach its storage stops before another one can start.
type lockLease struct {
	lock     dirlock.DirLock
	interval time.Duration
	budget   time.Duration
	expiry   atomic.Pointer[time.Time]
}

// startLockLease renews a newly acquired lock and starts the lease when the
// renewal that succeeds starts. Acquiring can stall after the lock is taken,
// long enough for a standby to take it over, so the time it returns is no safe
// start. A failed renewal is retried as run retries it. It fails when the lock
// is lost, ctx ends, or no renewal succeeds within the lease, and then releases
// the lock once storage allows.
func startLockLease(ctx context.Context, lock dirlock.DirLock, staleThreshold time.Duration) (*lockLease, error) {
	lease := newLockLease(lock, staleThreshold, time.Now())
	release := func() {
		if err := lock.Unlock(); err != nil {
			logger.Error(ctx, "Failed to release scheduler lock after a failed renewal", tag.Error(err))
		}
	}
	renewed := make(chan error, 1)
	// Releasing touches the same storage as renewing, so it runs here too and
	// the deadline bounds both.
	go func() {
		err := lease.confirm(ctx)
		if err != nil {
			release()
		}
		renewed <- err
	}()

	deadline := time.NewTimer(time.Until(*lease.expiry.Load()))
	defer deadline.Stop()
	select {
	case err := <-renewed:
		if err != nil {
			return nil, err
		}
		if !lease.expired() {
			return lease, nil
		}
		go release()
	case <-deadline.C:
		// A renewal that succeeds after the deadline still holds the lock.
		go func() {
			if <-renewed == nil {
				release()
			}
		}()
	}
	return nil, lease.notRenewed()
}

// confirm renews the lock until a renewal succeeds, and then counts the lease
// from the start of that renewal. It retries a failed renewal every interval,
// and returns an error once the lock is lost, ctx ends, or the lease has run
// out.
func (l *lockLease) confirm(ctx context.Context) error {
	retry := time.NewTicker(l.interval)
	defer retry.Stop()
	for {
		start := time.Now()
		err := l.lock.Heartbeat(ctx)
		if err == nil {
			l.renewedAt(start)
			return nil
		}
		if lockGone(err) {
			return err
		}
		logger.Warn(ctx, "Failed to renew scheduler lock, will retry", tag.Error(err))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
		if l.expired() {
			return err
		}
	}
}

// newLockLease returns a lease that counts from renewed, the start of the call
// that last renewed lock.
func newLockLease(lock dirlock.DirLock, staleThreshold time.Duration, renewed time.Time) *lockLease {
	if staleThreshold <= 0 {
		staleThreshold = defaultLockStaleThreshold
	}
	interval := min(maxLockHeartbeatInterval, staleThreshold/4)
	lease := &lockLease{
		lock:     lock,
		interval: interval,
		budget:   staleThreshold - interval,
	}
	lease.renewedAt(renewed)
	return lease
}

// renewedAt counts the lease from start, the start of a renewal that
// succeeded. Renewals can overlap, so one that started earlier than the last
// counted leaves the lease as it is.
func (l *lockLease) renewedAt(start time.Time) {
	expiry := start.Add(l.budget)
	for {
		current := l.expiry.Load()
		if current != nil && !expiry.After(*current) {
			return
		}
		if l.expiry.CompareAndSwap(current, &expiry) {
			return
		}
	}
}

// notRenewed is the error of a lease that ran out.
func (l *lockLease) notRenewed() error {
	return fmt.Errorf("scheduler lock was not renewed within %s", l.budget)
}

// renewNow renews the lock once, apart from the renewals of run, and returns
// an error once the lock is lost or the lease has run out, as run does. A
// renewal that fails otherwise leaves the lease as it was. It waits for the
// renewal no longer than the lease lasts, since a slower one renews nothing,
// and the end of ctx does not cut the renewal short: a stopping scheduler
// renews under a context that has ended.
func (l *lockLease) renewNow(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	start := time.Now()
	// A renewal runs on its own goroutine, as in run.
	renewed := make(chan error, 1)
	go func() {
		renewed <- l.lock.Heartbeat(ctx)
	}()
	timeout := time.NewTimer(l.budget)
	defer timeout.Stop()

	select {
	case err := <-renewed:
		switch {
		case err == nil:
			l.renewedAt(start)
		case lockGone(err):
			return err
		default:
			logger.Warn(ctx, "Failed to renew scheduler lock", tag.Error(err))
		}
	case <-timeout.C:
	}
	if l.expired() {
		return l.notRenewed()
	}
	return nil
}

// expired reports whether the instance can no longer trust that it is active.
func (l *lockLease) expired() bool {
	return !time.Now().Before(*l.expiry.Load())
}

// run renews the lease until done closes or ctx ends, and then returns nil. It
// returns an error once the lock is lost or the lease runs out. A renewal runs
// on its own goroutine, because a hard-mounted filesystem can block it forever.
func (l *lockLease) run(ctx context.Context, done <-chan any) error {
	type beat struct {
		start time.Time
		err   error
	}

	deadline := time.NewTimer(time.Until(*l.expiry.Load()))
	defer deadline.Stop()
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()

	results := make(chan beat, 1)
	inFlight := false

	for {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			// renewNow may have renewed the lease since the timer was set.
			if !l.expired() {
				deadline.Reset(time.Until(*l.expiry.Load()))
				continue
			}
			return l.notRenewed()
		case <-ticker.C:
			if inFlight {
				continue
			}
			inFlight = true
			start := time.Now()
			go func() {
				results <- beat{start: start, err: l.lock.Heartbeat(ctx)}
			}()
		case result := <-results:
			inFlight = false
			if result.err == nil {
				l.renewedAt(result.start)
				deadline.Reset(time.Until(*l.expiry.Load()))
				continue
			}
			if lockGone(result.err) {
				return result.err
			}
			logger.Warn(ctx, "Failed to renew scheduler lock, will retry", tag.Error(result.err))
		}
	}
}

// lockGone reports whether a renewal failed because the lock is no longer
// held, which retrying cannot fix.
func lockGone(err error) bool {
	return errors.Is(err, dirlock.ErrLockNotHeld) || errors.Is(err, dirlock.ErrNotLocked)
}
