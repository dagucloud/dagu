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
	lost := fmt.Errorf("%w: %v", ErrLockLost, cause)
	s.lockLost.Store(&lost)
	logger.Error(ctx, "Scheduler lock lost, self-fencing", tag.Error(cause))

	// Clear lockHeld BEFORE calling Stop. This makes releaseDirLock skip Unlock,
	// so a scheduler that just lost ownership cannot remove a replacement lock
	// acquired by another process.
	s.lockHeld.Store(false)

	s.armFenceWatchdog(lost)
	s.Stop(ctx)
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

func (s *Scheduler) leaseLostError() error {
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
	return nil, fmt.Errorf("scheduler lock was not renewed within %s", lease.budget)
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

func (l *lockLease) renewedAt(start time.Time) {
	expiry := start.Add(l.budget)
	for {
		cur := l.expiry.Load()
		if cur != nil && !expiry.After(*cur) {
			return
		}
		if l.expiry.CompareAndSwap(cur, &expiry) {
			return
		}
	}
}

// renewNow runs one lock renewal bounded by the lease budget (and ctx deadline)
// so a stalled filesystem cannot block shutdown or startup cleanup forever.
func (l *lockLease) renewNow(ctx context.Context) error {
	wait := l.budget
	if wait <= 0 {
		wait = defaultLockStaleThreshold - maxLockHeartbeatInterval
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
	}
	if wait <= 0 {
		return context.DeadlineExceeded
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- l.lock.Heartbeat(ctx)
	}()
	select {
	case err := <-done:
		if err != nil {
			return err
		}
		l.renewedAt(start)
		return nil
	case <-timer.C:
		return context.DeadlineExceeded
	}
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
			if rem := time.Until(*l.expiry.Load()); rem > 0 {
				deadline.Reset(rem)
				continue
			}
			return fmt.Errorf("scheduler lock was not renewed within %s", l.budget)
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
