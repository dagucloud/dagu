// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each watcher receives the events of the paths it added and of their
// entries, and every watcher receives the errors.
func TestSharedRoutesEventsByPath(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	weather, sim := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = weather.Close(); _ = sim.Close() })
	weatherDir, simDir := filepath.Join("projects", "weather"), filepath.Join("projects", "sim")
	require.NoError(t, weather.Add(weatherDir))
	require.NoError(t, sim.Add(simDir))
	require.Len(t, backends.opened, 1, "both share one underlying watcher")
	backend := backends.opened[0]

	backend.events <- fsnotify.Event{Name: filepath.Join(weatherDir, "a.yaml"), Op: fsnotify.Write}
	backend.events <- fsnotify.Event{Name: simDir, Op: fsnotify.Remove}
	assert.Equal(t, filepath.Join(weatherDir, "a.yaml"), receive(t, weather.Events()).Name)
	assert.Equal(t, simDir, receive(t, sim.Events()).Name)
	assert.Empty(t, weather.Events())
	assert.Empty(t, sim.Events())

	backend.errors <- errors.New("boom")
	assert.EqualError(t, receive(t, weather.Errors()), "boom")
	assert.EqualError(t, receive(t, sim.Errors()), "boom")
}

// A path two watchers hold stays watched until both remove it.
func TestSharedKeepsPathWhileHeld(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	a, b := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	require.NoError(t, a.Add("calendars"))
	require.NoError(t, b.Add("calendars"))
	backend := backends.opened[0]

	require.NoError(t, a.Remove("calendars"))
	assert.Empty(t, backend.removed())
	backend.events <- fsnotify.Event{Name: filepath.Join("calendars", "x.yaml"), Op: fsnotify.Write}
	receive(t, b.Events())
	assert.Empty(t, a.Events())

	require.NoError(t, b.Remove("calendars"))
	assert.Equal(t, []string{"calendars"}, backend.removed())
}

// The underlying watcher closes with the last watcher, and opens again with
// the next one.
func TestSharedClosesWithLastWatcher(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	a, b := shared.Watcher(), shared.Watcher()
	require.NoError(t, a.Close())
	assert.False(t, backends.opened[0].isClosed())
	require.NoError(t, b.Close())
	assert.True(t, backends.opened[0].isClosed())
	_, open := <-a.Events()
	assert.False(t, open, "Events closes with the watcher")

	c := shared.Watcher()
	t.Cleanup(func() { _ = c.Close() })
	require.Len(t, backends.opened, 2)
	require.NoError(t, c.Add("dags"))
}

// A watcher that falls behind loses events and learns of it, even with
// its error queue full, without holding back the others. Its paths are
// watched again, since a directory made again meanwhile lost its watch.
func TestSharedReportsOverflowToSlowWatcher(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	slow, fast := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = slow.Close(); _ = fast.Close() })
	require.NoError(t, slow.Add("dags"))
	require.NoError(t, fast.Add("dags"))
	backend := backends.opened[0]
	for range sharedQueuedErrors {
		backend.errors <- errors.New("noise")
		receive(t, fast.Errors())
	}
	added := backend.added()

	for range sharedQueuedEvents + 1 {
		backend.events <- fsnotify.Event{Name: filepath.Join("dags", "a.yaml"), Op: fsnotify.Write}
		receive(t, fast.Events())
	}
	assert.Len(t, slow.Events(), sharedQueuedEvents)
	var last error
	for range sharedQueuedErrors {
		last = receive(t, slow.Errors())
	}
	assert.ErrorIs(t, last, fsnotify.ErrEventOverflow)
	assert.Equal(t, append(added, "dags"), backend.added())
}

// Two watchers that add one directory under two spellings, one through a
// symlink, each receive its events under their own spelling.
func TestSharedRoutesEventsOfAliasedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	link := filepath.Join(root, "link")
	require.NoError(t, os.Mkdir(real, 0o750))
	require.NoError(t, os.Symlink(real, link))
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	viaLink, viaReal := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = viaLink.Close(); _ = viaReal.Close() })
	require.NoError(t, viaLink.Add(link))
	require.NoError(t, viaReal.Add(real))

	// The underlying watcher spells events as the first watch did.
	backends.opened[0].events <- fsnotify.Event{Name: filepath.Join(link, "base.yaml"), Op: fsnotify.Write}
	assert.Equal(t, filepath.Join(link, "base.yaml"), receive(t, viaLink.Events()).Name)
	assert.Equal(t, filepath.Join(real, "base.yaml"), receive(t, viaReal.Events()).Name)

	// inotify keeps one watch for every spelling, so it is removed, under
	// each spelling, only once no spelling is held.
	require.NoError(t, viaLink.Close())
	assert.Empty(t, backends.opened[0].removed())
	backends.opened[0].events <- fsnotify.Event{Name: filepath.Join(link, "next.yaml"), Op: fsnotify.Create}
	assert.Equal(t, filepath.Join(real, "next.yaml"), receive(t, viaReal.Events()).Name)
	require.NoError(t, viaReal.Remove(real))
	assert.ElementsMatch(t, []string{link, real}, backends.opened[0].removed())
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		require.FailNow(t, "nothing received")
	}
	var zero T
	return zero
}

type fakeBackends struct {
	opened []*fakeBackend
}

func (f *fakeBackends) open() FileWatcher {
	backend := &fakeBackend{events: make(chan fsnotify.Event), errors: make(chan error)}
	f.opened = append(f.opened, backend)
	return backend
}

// fakeBackend is an underlying watcher whose events and errors the test
// sends.
type fakeBackend struct {
	events chan fsnotify.Event
	errors chan error

	mu      sync.Mutex
	adds    []string
	removes []string
	closed  bool
}

func (f *fakeBackend) Events() <-chan fsnotify.Event { return f.events }
func (f *fakeBackend) Errors() <-chan error          { return f.errors }

func (f *fakeBackend) Add(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, name)
	return nil
}

func (f *fakeBackend) added() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.adds)
}

func (f *fakeBackend) Remove(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, name)
	return nil
}

func (f *fakeBackend) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeBackend) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.removes
}

func (f *fakeBackend) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}
