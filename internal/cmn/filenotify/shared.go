// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
)

var errSharedWatcherClosed = errors.New("file watcher is closed")

// Shared lends one file watcher to several users, so they hold one
// inotify instance between them rather than one each.
//
// Each watcher it hands out receives the events of the paths it added: an
// event names the added path or an entry of the added directory, spelled
// as that watcher added it. Every error goes to every watcher. The
// underlying watcher opens with the first watcher handed out and closes
// with the last one.
//
// A path is watched under the path it resolves to, so two spellings of one
// directory, such as a symlink and its target, share one watch, which
// stays while any watcher holds either. Each watcher queues its events as
// one of its own would, and receives fsnotify.ErrEventOverflow when it
// falls behind or the underlying watcher drops events.
type Shared struct {
	newWatcher func() FileWatcher

	// opMu serializes the calls to the underlying watcher, which may wait
	// on a slow file system, so routing under mu never waits on them. A
	// caller that takes both takes opMu first.
	opMu sync.Mutex
	mu   sync.Mutex
	// base is the underlying watcher, nil while no watcher is open; stop
	// ends the loop that reads it. Both locks guard it.
	base FileWatcher
	stop chan struct{}
	// holds maps each watched resolved path to the watchers that hold it,
	// each with the spelling it added.
	holds map[string][]sharedHold
	open  int
}

type sharedHold struct {
	watcher *sharedWatcher
	name    string
}

// NewShared returns a Shared whose underlying watcher newWatcher opens.
func NewShared(newWatcher func() FileWatcher) *Shared {
	return &Shared{newWatcher: newWatcher, holds: make(map[string][]sharedHold)}
}

// Watcher returns a new watcher that shares the underlying one.
func (s *Shared) Watcher() FileWatcher {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base == nil {
		s.base, s.stop = s.newWatcher(), make(chan struct{})
		go s.loop(s.base, s.stop)
	}
	s.open++
	w := &sharedWatcher{
		shared: s,
		events: make(chan fsnotify.Event),
		errors: make(chan error),
		reals:  make(map[string]string),
	}
	// The wrapper reads w's channels at once and queues what its user has
	// not read yet, so routing never waits on a user.
	return newFSNotifyWatcher(w, w.events, w.errors)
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

// route hands event to the watchers that hold its path or its directory,
// each under its own spelling.
func (s *Shared) route(base FileWatcher, event fsnotify.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base != base {
		return
	}
	// A watcher that holds a directory under two spellings receives the
	// event under each.
	seen := make(map[sharedHold]bool)
	for _, key := range []string{event.Name, filepath.Dir(event.Name)} {
		for _, hold := range s.holds[key] {
			renamed := event
			renamed.Name = hold.name + strings.TrimPrefix(event.Name, key)
			if sent := (sharedHold{watcher: hold.watcher, name: renamed.Name}); !seen[sent] {
				seen[sent] = true
				hold.watcher.events <- renamed
			}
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
	for _, holds := range s.holds {
		for _, hold := range holds {
			if !seen[hold.watcher] {
				seen[hold.watcher] = true
				hold.watcher.errors <- err
			}
		}
	}
}

// sharedWatcher is the backend of a watcher a Shared hands out. Its
// fields other than the channels change under both of the Shared's locks.
type sharedWatcher struct {
	shared *Shared
	events chan fsnotify.Event
	errors chan error
	closed bool
	// reals maps each path the watcher holds to the path it resolved to.
	reals map[string]string
}

// Add watches name. The underlying watcher is asked again when name is
// held already, since a directory made again under the same name needs a
// new watch, and a symlink may resolve elsewhere now.
func (w *sharedWatcher) Add(name string) error {
	s := w.shared
	real := resolve(name)
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if w.closed {
		return errSharedWatcherClosed
	}
	old, held := w.reals[name]
	if held && old != real {
		s.release(w, name)
		held = false
	}
	if held {
		if err := s.base.Add(real); err != nil && !errors.Is(err, errWatchExists) {
			return err
		}
		return nil
	}
	// The route goes up before the watch, so an event that comes as soon
	// as the watch does, such as the directory's removal, reaches w.
	s.mu.Lock()
	w.reals[name] = real
	s.holds[real] = append(s.holds[real], sharedHold{watcher: w, name: name})
	s.mu.Unlock()
	if err := s.base.Add(real); err != nil && !errors.Is(err, errWatchExists) {
		// A watch can fail part way, holding what it registered so far.
		if s.dropHold(w, name, real) {
			_ = s.base.Remove(real)
		}
		return err
	}
	return nil
}

// Remove stops watching name; the underlying watcher stops once no
// watcher holds what it resolved to.
func (w *sharedWatcher) Remove(name string) error {
	s := w.shared
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if w.closed {
		return errSharedWatcherClosed
	}
	s.release(w, name)
	return nil
}

// Close releases every path the watcher holds and ends its channels.
func (w *sharedWatcher) Close() error {
	s := w.shared
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if w.closed {
		return nil
	}
	for name := range w.reals {
		s.release(w, name)
	}
	s.mu.Lock()
	w.closed = true
	close(w.events)
	close(w.errors)
	s.open--
	base := s.base
	if s.open == 0 {
		close(s.stop)
		s.base, s.stop = nil, nil
	}
	s.mu.Unlock()
	if s.open > 0 {
		return nil
	}
	return base.Close()
}

// release drops the hold of w on name. The caller holds s.opMu.
func (s *Shared) release(w *sharedWatcher, name string) {
	real, held := w.reals[name]
	if held && s.dropHold(w, name, real) {
		_ = s.base.Remove(real)
	}
}

// dropHold drops the hold of w on name, which resolved to real, and
// reports whether no watcher holds real any longer. The caller holds
// s.opMu.
func (s *Shared) dropHold(w *sharedWatcher, name, real string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(w.reals, name)
	holds := slices.DeleteFunc(s.holds[real], func(hold sharedHold) bool {
		return hold.watcher == w && hold.name == name
	})
	if len(holds) > 0 {
		s.holds[real] = holds
		return false
	}
	delete(s.holds, real)
	return true
}

// resolve returns the path name resolves to, or name when it cannot be
// resolved.
func resolve(name string) string {
	if real, err := filepath.EvalSymlinks(name); err == nil {
		return real
	}
	return name
}
