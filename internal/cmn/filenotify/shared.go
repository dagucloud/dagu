// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

var (
	errSharedWatcherClosed = errors.New("file watcher is closed")
	errSharedWatcherBusy   = errors.New("file watcher is busy adding another watch")
)

// sharedAddWait bounds how long an Add waits for another watcher's call
// to the underlying watcher.
const sharedAddWait = 5 * time.Second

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

	// op, a lock of one slot, serializes the calls to the underlying
	// watcher, which may wait on a slow file system; mu guards the rest,
	// and is never held during such a call, so routing and closing never
	// wait on one. A caller that takes both takes op first.
	op chan struct{}
	mu sync.Mutex
	// addWait is how long an Add waits for op.
	addWait time.Duration
	// base is the underlying watcher, nil while no watcher is open; stop
	// ends the loop that reads it.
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
	return &Shared{
		newWatcher: newWatcher,
		op:         make(chan struct{}, 1),
		addWait:    sharedAddWait,
		holds:      make(map[string][]sharedHold),
	}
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

// sharedWatcher is the backend of a watcher a Shared hands out. The
// Shared's mu guards its fields other than the channels.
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
	// Another watcher's Add may wait on a stalled file system; this one
	// gives up after a while, so its caller can stop or try again later.
	// A free op is taken first: a select with both cases ready picks at
	// random, so a late wake-up must not report busy when nothing is.
	select {
	case s.op <- struct{}{}:
	default:
		select {
		case s.op <- struct{}{}:
		case <-time.After(s.addWait):
			return errSharedWatcherBusy
		}
	}
	defer func() { <-s.op }()
	s.mu.Lock()
	if w.closed {
		s.mu.Unlock()
		return errSharedWatcherClosed
	}
	base := s.base
	old, held := w.reals[name]
	rewatch := held && old == real
	moved := held && old != real && s.dropHold(w, name, old)
	if !rewatch {
		// The route goes up before the watch, so an event that comes as
		// soon as the watch does, such as the directory's removal,
		// reaches w.
		w.reals[name] = real
		s.holds[real] = append(s.holds[real], sharedHold{watcher: w, name: name})
	}
	s.mu.Unlock()
	if moved {
		_ = base.Remove(old)
	}
	if err := base.Add(real); err != nil {
		if rewatch {
			// The watch held from before is kept; the caller may try
			// again.
			return err
		}
		// A watch can fail part way, holding what it registered so far.
		s.mu.Lock()
		gone := s.dropHold(w, name, real)
		s.mu.Unlock()
		if gone {
			_ = base.Remove(real)
		}
		return err
	}
	return nil
}

// Remove stops watching name; the underlying watcher stops once no
// watcher holds what it resolved to.
func (w *sharedWatcher) Remove(name string) error {
	s := w.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return errSharedWatcherClosed
	}
	if real, held := w.reals[name]; held && s.dropHold(w, name, real) {
		go s.unwatch(s.base, []string{real}, false)
	}
	return nil
}

// Close releases every path the watcher holds and ends its channels. It
// returns without waiting on the underlying watcher, which may be busy
// with another watcher's Add on a slow file system.
func (w *sharedWatcher) Close() error {
	s := w.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	var gone []string
	for name, real := range w.reals {
		if s.dropHold(w, name, real) {
			gone = append(gone, real)
		}
	}
	close(w.events)
	close(w.errors)
	s.open--
	base, last := s.base, s.open == 0
	if last {
		close(s.stop)
		s.base, s.stop = nil, nil
	}
	go s.unwatch(base, gone, last)
	return nil
}

// unwatch removes from base the paths no watcher held, unless one holds
// them again by now, or closes base once its last watcher closed.
func (s *Shared) unwatch(base FileWatcher, paths []string, closeBase bool) {
	s.op <- struct{}{}
	defer func() { <-s.op }()
	if closeBase {
		_ = base.Close()
		return
	}
	for _, real := range paths {
		s.mu.Lock()
		held := s.base != base || len(s.holds[real]) > 0
		s.mu.Unlock()
		if !held {
			_ = base.Remove(real)
		}
	}
}

// dropHold drops the hold of w on name, which resolved to real, and
// reports whether no watcher holds real any longer. The caller holds
// s.mu.
func (s *Shared) dropHold(w *sharedWatcher, name, real string) bool {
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
