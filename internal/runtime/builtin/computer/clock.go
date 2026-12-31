// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"context"
	"sync"
	"time"
)

// activeContext bounds an operation by the time it spends working. The
// time a step spends waiting for a person to stop using the desktop is
// paused out, so a task is not failed for someone typing in another window
// while it runs; the wait itself has its own cap.
type activeContext struct {
	context.Context
	mu    sync.Mutex
	done  chan struct{}
	err   error
	timer *time.Timer
	// left is the working time the operation may still use.
	left time.Duration
	// since is when the current span of working time began, or zero while
	// the clock is paused.
	since time.Time
}

// withActiveTimeout returns a context that expires after timeout of working
// time, and a function that releases it.
func withActiveTimeout(parent context.Context, timeout time.Duration) (*activeContext, context.CancelFunc) {
	c := &activeContext{Context: parent, done: make(chan struct{}), left: timeout, since: time.Now()}
	c.timer = time.AfterFunc(timeout, func() { c.finish(context.DeadlineExceeded) })
	stop := context.AfterFunc(parent, func() { c.finish(parent.Err()) })
	return c, func() {
		stop()
		c.timer.Stop()
		c.finish(context.Canceled)
	}
}

func (c *activeContext) finish(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
}

func (c *activeContext) Done() <-chan struct{} { return c.done }

func (c *activeContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Deadline is the earlier of the parent's deadline and the end of the
// working time, which is known only while the clock runs.
func (c *activeContext) Deadline() (time.Time, bool) {
	parent, ok := c.Context.Deadline()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.since.IsZero() {
		return parent, ok
	}
	if own := c.since.Add(c.left); !ok || own.Before(parent) {
		return own, true
	}
	return parent, true
}

// pause stops the clock while the step waits for something that is not its
// own work.
func (c *activeContext) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.since.IsZero() || c.err != nil {
		return
	}
	c.timer.Stop()
	c.left = max(c.left-time.Since(c.since), 0)
	c.since = time.Time{}
}

// resume restarts the clock with the working time that was left.
func (c *activeContext) resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.since.IsZero() || c.err != nil {
		return
	}
	c.since = time.Now()
	c.timer.Reset(c.left)
}
