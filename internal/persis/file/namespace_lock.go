// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

const (
	// lifecycleLockDirName is the directory in paths.data_dir whose lock
	// serializes the creates and deletes of namespaces across processes.
	lifecycleLockDirName = "namespaces-lifecycle.lock"
	lifecycleLockStale   = 30 * time.Second
)

var (
	// lifecycleLockWait bounds the wait for another create or delete.
	lifecycleLockWait = 10 * time.Second
	// lifecycleLockBeat renews the lock well within lifecycleLockStale.
	lifecycleLockBeat = 5 * time.Second
)

// withLifecycleLock runs fn while holding the lock that one create or
// delete of a namespace holds at a time, in every process that shares
// paths.data_dir. It returns an error wrapping namespace.ErrLifecycleBusy
// when another one holds the lock longer than lifecycleLockWait. A lock
// left by a process that died is taken over once it goes stale.
//
// fn calls held before each change that only the holder may make. held
// renews the lock, and returns an error wrapping namespace.ErrLifecycleBusy
// once another process has taken it over, as it may after this one
// stalled past lifecycleLockStale, and another error when it cannot check
// or renew the lock.
func withLifecycleLock(ctx context.Context, cfg *config.Config, fn func(held func() error) error) error {
	dir := filepath.Join(cfg.Paths.DataDir, lifecycleLockDirName)
	if err := fileutil.MkdirAll(dir, namespaceDirPermission); err != nil {
		return fmt.Errorf("create the namespace lifecycle lock %s: %w", dir, err)
	}
	// Staleness is judged by the lock's modification time: a contender
	// that watched the heartbeat instead would wait out a full
	// lifecycleLockStale, longer than lifecycleLockWait.
	lock := dirlock.New(dir, &dirlock.LockOptions{StaleThreshold: lifecycleLockStale})
	waitCtx, cancel := context.WithTimeout(ctx, lifecycleLockWait)
	err := lock.Lock(waitCtx)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return namespace.ErrLifecycleBusy
	}
	if err != nil {
		return fmt.Errorf("lock %s: %w", dir, err)
	}
	defer func() { _ = lock.Unlock() }()

	// The heartbeat lasts as long as fn, also after the caller gives up, so
	// that no other process takes the lock while fn still removes files.
	beatCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	beaten := make(chan struct{})
	go func() {
		defer close(beaten)
		ticker := time.NewTicker(lifecycleLockBeat)
		defer ticker.Stop()
		for {
			select {
			case <-beatCtx.Done():
				return
			case <-ticker.C:
				_ = lock.Heartbeat(beatCtx)
			}
		}
	}()
	defer func() {
		stop()
		<-beaten
	}()
	return fn(func() error {
		err := lock.Heartbeat(ctx)
		switch {
		case err == nil:
			return nil
		// ErrNotLocked follows a background renewal that found the lock lost.
		case errors.Is(err, dirlock.ErrLockNotHeld), errors.Is(err, dirlock.ErrNotLocked):
			return fmt.Errorf("%w: another process took the lock over", namespace.ErrLifecycleBusy)
		default:
			// A lock that cannot be checked is not known to be held.
			return fmt.Errorf("renew the namespace lifecycle lock: %w", err)
		}
	})
}
