// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"path/filepath"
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

// A watcher that falls behind loses events and learns of it, without
// holding back the others.
func TestSharedReportsOverflowToSlowWatcher(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	slow, fast := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = slow.Close(); _ = fast.Close() })
	require.NoError(t, slow.Add("dags"))
	require.NoError(t, fast.Add("dags"))
	backend := backends.opened[0]

	for range sharedQueuedEvents + 1 {
		backend.events <- fsnotify.Event{Name: filepath.Join("dags", "a.yaml"), Op: fsnotify.Write}
		receive(t, fast.Events())
	}
	assert.ErrorIs(t, receive(t, slow.Errors()), fsnotify.ErrEventOverflow)
	assert.Len(t, slow.Events(), sharedQueuedEvents)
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
	removes []string
	closed  bool
}

func (f *fakeBackend) Events() <-chan fsnotify.Event { return f.events }
func (f *fakeBackend) Errors() <-chan error          { return f.errors }
func (f *fakeBackend) Add(string) error              { return nil }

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
