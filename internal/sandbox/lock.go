// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"os"
	"time"

	"github.com/gofrs/flock"
)

// LockPoll is how often a process checks a lock that another holds.
const LockPoll = 50 * time.Millisecond

// LockWait takes lock, and waits while another process holds it, until ctx
// is done.
func LockWait(ctx context.Context, lock *flock.Flock) (unlock func(), err error) {
	ok, err := lock.TryLockContext(ctx, LockPoll)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ctx.Err()
	}
	return func() { _ = lock.Unlock() }, nil
}

// NewLock returns the lock of the file at path, which it makes if missing.
func NewLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDWR), flock.SetPermissions(0o600))
}
