// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/fsnotify/fsnotify"
)

// leaseWatchWarnInterval bounds how often a failing watch is logged. A
// burst of file events can report an error per dropped event.
const leaseWatchWarnInterval = time.Minute

// leaseReleaseWatcher watches the directory that holds the run leases.
type leaseReleaseWatcher struct {
	dir string
}

var _ dispatch.LeaseReleaseWatcher = leaseReleaseWatcher{}

// WatchReleases calls onRelease when a lease file is removed, and when the
// watch reports an error, since it may then have missed a removal.
func (w leaseReleaseWatcher) WatchReleases(ctx context.Context, onRelease func()) (func(), error) {
	if err := os.MkdirAll(w.dir, 0o750); err != nil {
		return nil, err
	}
	watcher, err := filenotify.NewEventWatcher()
	if err != nil {
		return nil, err
	}
	if err := watcher.Add(w.dir); err != nil {
		_ = watcher.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() { _ = watcher.Close() }()
		var warnedAt time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-watcher.Events():
				if !ok {
					return
				}
				if !event.Has(fsnotify.Remove) || filepath.Ext(event.Name) != ".json" {
					continue
				}
				// Some systems report the atomic replacement on a heartbeat
				// as a removal. A released lease leaves no record behind.
				if _, err := fileutil.Stat(event.Name); errors.Is(err, os.ErrNotExist) {
					onRelease()
				}
			case err, ok := <-watcher.Errors():
				if !ok {
					return
				}
				if now := time.Now(); now.Sub(warnedAt) >= leaseWatchWarnInterval {
					warnedAt = now
					logger.Warn(ctx, "Lease watch may have missed a release", tag.Error(err))
				}
				onRelease()
			}
		}
	})
	return func() {
		cancel()
		wg.Wait()
	}, nil
}
