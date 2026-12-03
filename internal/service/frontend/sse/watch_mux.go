// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/fsnotify/fsnotify"
)

var errWatchMuxClosed = errors.New("file watcher is closed")

// watchMux shares one file watcher among directory watchers, so they hold
// one inotify instance rather than one each. A path stays watched while any
// directory watcher holds it, and every event goes to each attached
// directory watcher, which keeps the events its scope covers.
//
// One lock serializes attaching, detaching, and event handling, so a
// directory watcher receives no event once it is detached, and no Add or
// Remove runs once Close begins: on Windows, one that races Close waits
// forever.
type watchMux struct {
	watcher filenotify.FileWatcher
	onReset func(reason string)

	mu sync.Mutex
	// holders maps each watched path to the directory watchers that hold it.
	holders   map[string][]*directoryWatcher
	consumers []*directoryWatcher
	closed    bool

	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// newWatchMux delivers the events of watcher until ctx ends or Close is
// called. onReset receives the watcher's errors, dropped events included,
// since they leave every directory watcher behind.
func newWatchMux(ctx context.Context, watcher filenotify.FileWatcher, onReset func(reason string)) *watchMux {
	m := &watchMux{
		watcher: watcher,
		onReset: onReset,
		holders: make(map[string][]*directoryWatcher),
		done:    make(chan struct{}),
	}
	m.wg.Go(func() {
		m.loop(ctx)
	})
	return m
}

// attach runs register, which adds the watches of c, and then delivers
// events to c. When register fails, c holds no watch and receives no event.
func (m *watchMux) attach(c *directoryWatcher, register func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errWatchMuxClosed
	}
	if err := register(); err != nil {
		m.releaseAll(c)
		return err
	}
	m.consumers = append(m.consumers, c)
	return nil
}

// detach stops delivering events to c and releases the paths it holds.
func (m *watchMux) detach(c *directoryWatcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.consumers = slices.DeleteFunc(m.consumers, func(other *directoryWatcher) bool {
		return other == c
	})
	m.releaseAll(c)
}

// Close stops delivering events and then closes the file watcher.
func (m *watchMux) Close() {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		m.mu.Unlock()
		close(m.done)
		// The loop adds and removes watches, so the watcher is closed only
		// once it returns.
		m.wg.Wait()
		_ = m.watcher.Close()
	})
}

// hold watches path for c. The caller holds m.mu.
//
// A directory watcher holds a path it already holds again only when the
// directory was made again or events were dropped, so the watch is added
// again: the earlier one may have gone with the directory it watched.
func (m *watchMux) hold(c *directoryWatcher, path string) error {
	holders := m.holders[path]
	held := slices.Contains(holders, c)
	if len(holders) == 0 || held {
		if err := m.watcher.Add(path); err != nil && !held {
			return err
		}
	}
	if !held {
		m.holders[path] = append(holders, c)
	}
	return nil
}

// release drops the hold of c on path, and stops watching path once no
// directory watcher holds it. The caller holds m.mu.
func (m *watchMux) release(c *directoryWatcher, path string) {
	holders := m.holders[path]
	if !slices.Contains(holders, c) {
		return
	}
	holders = slices.DeleteFunc(holders, func(other *directoryWatcher) bool {
		return other == c
	})
	if len(holders) > 0 {
		m.holders[path] = holders
		return
	}
	delete(m.holders, path)
	if !m.closed {
		_ = m.watcher.Remove(path)
	}
}

// releaseAll drops every hold of c. The caller holds m.mu.
func (m *watchMux) releaseAll(c *directoryWatcher) {
	for path, holders := range m.holders {
		if slices.Contains(holders, c) {
			m.release(c, path)
		}
	}
}

// forget drops the holds on a removed or renamed directory, and on the
// directories below it, that are no longer directories. A directory that
// exists again keeps its holds, since the removal can be dispatched after the
// directory was made again and watched. The caller holds m.mu.
func (m *watchMux) forget(path string) {
	if _, ok := m.holders[path]; !ok {
		return
	}
	for held := range m.holders {
		if isWithin(held, path) && !isDir(held) {
			delete(m.holders, held)
			_ = m.watcher.Remove(held)
		}
	}
}

// resync brings the watches up to date after dropped events, which may have
// included the removal or creation of directories. Held paths that are no
// longer directories are forgotten, and every directory watcher adds the
// watches of its scope again, which also watches the directories made
// while events were dropped.
func (m *watchMux) resync() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for path := range m.holders {
		if !isDir(path) {
			delete(m.holders, path)
			_ = m.watcher.Remove(path)
		}
	}
	for _, c := range m.consumers {
		// A scope that cannot be walked again keeps the watches it has; the
		// overflow resets the stream either way.
		_ = c.rewatch()
	}
}

func (m *watchMux) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.done:
			return
		case err, ok := <-m.watcher.Errors():
			if !ok {
				return
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				m.resync()
			}
			m.onReset(fmt.Sprintf("file watcher error: %v", err))
		case event, ok := <-m.watcher.Events():
			if !ok {
				return
			}
			m.dispatch(event)
		}
	}
}

func (m *watchMux) dispatch(event fsnotify.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		m.forget(event.Name)
	}
	for _, c := range m.consumers {
		c.handleEvent(event)
	}
}
