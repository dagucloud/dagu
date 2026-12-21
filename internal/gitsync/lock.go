// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"context"
	"sync"
)

// serviceLock serializes the operations of a service, some of which hold
// it while they reach the remote. A caller can stop waiting for it when its
// context ends. The zero value is unlocked.
type serviceLock struct {
	once sync.Once
	held chan struct{}
}

// slot returns the channel whose one buffered value marks l as locked.
func (l *serviceLock) slot() chan struct{} {
	l.once.Do(func() { l.held = make(chan struct{}, 1) })
	return l.held
}

// Lock waits until l is free and locks it.
func (l *serviceLock) Lock() {
	l.slot() <- struct{}{}
}

// LockContext locks l, or returns the error of ctx when ctx ends first.
func (l *serviceLock) LockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.slot() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock unlocks l, which must be locked.
func (l *serviceLock) Unlock() {
	select {
	case <-l.slot():
	default:
		panic("gitsync: unlock of an unlocked service lock")
	}
}
