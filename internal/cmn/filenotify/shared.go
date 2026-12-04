// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"path/filepath"
	"slices"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// Bounds of the queues of each watcher a Shared hands out. A watcher that
// falls further behind loses events and receives fsnotify.ErrEventOverflow.
const (
	sharedQueuedEvents = 256
	sharedQueuedErrors = 16
)

var errSharedWatcherClosed = errors.New("file watcher is closed")

// Shared lends one file watcher to several users, so they hold one
// inotify instance between them rather than one each.
//
// Each watcher it hands out receives the events of the paths it added: an
// event names the added path or an entry of the added directory. Every
// error goes to every watcher. A path stays watched while any watcher
// holds it. The underlying watcher opens with the first watcher handed out
// and closes with the last one.
type Shared struct {
	newWatcher func() FileWatcher

	mu sync.Mutex
	// base is the underlying watcher, nil while no watcher is open; stop
	// ends the loop that reads it.
	base FileWatcher
	stop chan struct{}
	// holders maps each watched path to the watchers that hold it.
	holders map[string][]*sharedWatcher
	open    int
}

// NewShared returns a Shared whose underlying watcher newWatcher opens.
func NewShared(newWatcher func() FileWatcher) *Shared {
	return &Shared{newWatcher: newWatcher, holders: make(map[string][]*sharedWatcher)}
}

// Watcher returns a new watcher that shares the underlying one.
func (s *Shared) Watcher() FileWatcher {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base == nil {
		s.base, s.stop = s.newWatcher(), make(chan struct{})
		go s.loop(s.base, s.stop)
	}
	s.open++
	return &sharedWatcher{
		shared: s,
		events: make(chan fsnotify.Event, sharedQueuedEvents),
		errors: make(chan error, sharedQueuedErrors),
	}
}

func (s *Shared) loop(base FileWatcher, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case event, ok := <-base.Events():
			if !ok {
				return
			}
			s.route(base, event)
		case err, ok := <-base.Errors():
			if !ok {
				return
			}
			s.broadcast(base, err)
		}
	}
}

// route hands event to the watchers that hold its path or its directory.
func (s *Shared) route(base FileWatcher, event fsnotify.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base != base {
		return
	}
	targets := slices.Clone(s.holders[event.Name])
	for _, w := range s.holders[filepath.Dir(event.Name)] {
		if !slices.Contains(targets, w) {
			targets = append(targets, w)
		}
	}
	for _, w := range targets {
		select {
		case w.events <- event:
		default:
			w.sendError(fsnotify.ErrEventOverflow)
		}
	}
}

func (s *Shared) broadcast(base FileWatcher, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base != base {
		return
	}
	seen := make(map[*sharedWatcher]bool)
	for _, holders := range s.holders {
		for _, w := range holders {
			if !seen[w] {
				seen[w] = true
				w.sendError(err)
			}
		}
	}
}

// sharedWatcher is a watcher a Shared hands out. Its fields other than
// the channels are guarded by the Shared's lock.
type sharedWatcher struct {
	shared *Shared
	events chan fsnotify.Event
	errors chan error
	closed bool
}

var _ FileWatcher = (*sharedWatcher)(nil)

func (w *sharedWatcher) Events() <-chan fsnotify.Event { return w.events }

func (w *sharedWatcher) Errors() <-chan error { return w.errors }

// Add watches name. The underlying watcher is asked again even when
// another watcher holds name, since a directory made again under the same
// name needs a new watch.
func (w *sharedWatcher) Add(name string) error {
	s := w.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return errSharedWatcherClosed
	}
	holders := s.holders[name]
	held := slices.Contains(holders, w)
	if held {
		_ = s.base.Add(name)
		return nil
	}
	if err := s.base.Add(name); err != nil && !errors.Is(err, errWatchExists) {
		return err
	}
	s.holders[name] = append(holders, w)
	return nil
}

// Remove stops watching name; the underlying watcher stops once no
// watcher holds it.
func (w *sharedWatcher) Remove(name string) error {
	s := w.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return errSharedWatcherClosed
	}
	s.release(w, name)
	return nil
}

// Close releases every path the watcher holds and closes its channels.
func (w *sharedWatcher) Close() error {
	s := w.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	for name := range s.holders {
		s.release(w, name)
	}
	close(w.events)
	close(w.errors)
	s.open--
	if s.open > 0 {
		return nil
	}
	base := s.base
	close(s.stop)
	s.base, s.stop = nil, nil
	return base.Close()
}

// release drops the hold of w on name. The caller holds s.mu.
func (s *Shared) release(w *sharedWatcher, name string) {
	holders := s.holders[name]
	if !slices.Contains(holders, w) {
		return
	}
	holders = slices.DeleteFunc(holders, func(other *sharedWatcher) bool { return other == w })
	if len(holders) > 0 {
		s.holders[name] = holders
		return
	}
	delete(s.holders, name)
	_ = s.base.Remove(name)
}

// sendError hands err to w unless its queue is full. The caller holds the
// Shared's lock.
func (w *sharedWatcher) sendError(err error) {
	select {
	case w.errors <- err:
	default:
	}
}
