// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/fsnotify/fsnotify"
)

// WatchDAGRunLeaseReleases calls wake when a coordinator removes a lease.
// The caller must stop the watch with the returned function.
func WatchDAGRunLeaseReleases(ctx context.Context, paths config.PathsConfig, wake func()) (func(), error) {
	dir := serverCollectionSpecs(paths)[persis.CollectionDAGRunLeases].dir
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	watcher, err := filenotify.NewEventWatcher()
	if err != nil {
		return nil, err
	}
	if err := watcher.Add(dir); err != nil {
		_ = watcher.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() { _ = watcher.Close() }()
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
					wake()
				}
			case err, ok := <-watcher.Errors():
				if !ok {
					return
				}
				logger.Warn(ctx, "Lease watch may have missed a release", tag.Error(err))
				wake()
			}
		}
	})
	return func() {
		cancel()
		wg.Wait()
	}, nil
}
