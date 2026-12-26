// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
)

// earlyCLI is the download of the build of an agent CLI for a sandbox that
// Dagu still makes, so that the step waits for the longer of the downloads of
// the image and of the build, and not for one after the other. It holds the
// build until close. The methods do nothing on nil, a step without such a
// download.
type earlyCLI struct {
	cancel context.CancelFunc
	// done is closed once the download ended, and held is set by then,
	// unless it failed.
	done chan struct{}
	held *clicache.Held
}

// startEarlyCLI runs fetch, the download of a build, until it ends or close
// or stop ends it. The end of ctx does not: the context that opens a sandbox
// ends once it is open.
func startEarlyCLI(ctx context.Context, fetch func(context.Context) (*clicache.Held, error)) *earlyCLI {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e := &earlyCLI{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(e.done)
		// The step fetches the build again when it is not in place, so its
		// own fetch tells of an error that lasts.
		e.held, _ = fetch(ctx)
	}()
	return e
}

// wait waits until the download ended, or returns the error of ctx.
func (e *earlyCLI) wait(ctx context.Context) error {
	if e == nil {
		return nil
	}
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stop ends the download, and returns once it ended.
func (e *earlyCLI) stop() {
	if e == nil {
		return
	}
	e.cancel()
	<-e.done
}

// close ends the download and the hold of its build.
func (e *earlyCLI) close() error {
	e.stop()
	if e == nil || e.held == nil {
		return nil
	}
	return e.held.Release()
}
