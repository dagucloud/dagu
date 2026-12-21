// Copyright The Dagu Authors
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
	weatherDir, simDir := filepath.Join("namespaces", "weather"), filepath.Join("namespaces", "sim")
	require.NoError(t, weather.Add(weatherDir))
	require.NoError(t, sim.Add(simDir))
	require.Len(t, backends.opened, 1, "both share one underlying watcher")
	backend := backends.opened[0]

	backend.events <- fsnotify.Event{Name: filepath.Join(weatherDir, "a.yaml"), Op: fsnotify.Write}
	backend.events <- fsnotify.Event{Name: simDir, Op: fsnotify.Remove}
	assert.Equal(t, filepath.Join(weatherDir, "a.yaml"), receive(t, weather.Events()).Name)
	assert.Equal(t, simDir, receive(t, sim.Events()).Name)
	backend.errors <- errors.New("boom")
	assert.EqualError(t, receive(t, weather.Errors()), "boom")
	assert.EqualError(t, receive(t, sim.Errors()), "boom")
	assert.Empty(t, weather.Events())
	assert.Empty(t, sim.Events())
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

	require.NoError(t, b.Remove("calendars"))
	assert.Eventually(t, func() bool { return slices.Equal([]string{"calendars"}, backend.removed()) }, 5*time.Second, time.Millisecond)
}

// Two watchers that add one directory under two spellings, one through a
// symlink, share one watch on what it resolves to, and each receives its
// events under its own spelling. The watch goes with the last of them.
func TestSharedWatchesAliasesOnce(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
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
	backend := backends.opened[0]
	assert.Equal(t, []string{real, real}, backend.added())

	backend.events <- fsnotify.Event{Name: filepath.Join(real, "base.yaml"), Op: fsnotify.Write}
	assert.Equal(t, filepath.Join(link, "base.yaml"), receive(t, viaLink.Events()).Name)
	assert.Equal(t, filepath.Join(real, "base.yaml"), receive(t, viaReal.Events()).Name)

	require.NoError(t, viaLink.Close())
	assert.Empty(t, backend.removed())
	require.NoError(t, viaReal.Remove(real))
	assert.Eventually(t, func() bool { return slices.Equal([]string{real}, backend.removed()) }, 5*time.Second, time.Millisecond)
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
	assert.Eventually(t, backends.opened[0].isClosed, 5*time.Second, time.Millisecond)
	_, open := <-a.Events()
	assert.False(t, open, "Events closes with the watcher")

	c := shared.Watcher()
	t.Cleanup(func() { _ = c.Close() })
	require.Len(t, backends.opened, 2)
	require.NoError(t, c.Add("dags"))
}

// A watcher that falls behind loses events and learns of it, without
// holding back the others; so does every watcher when the underlying one
// drops events.
func TestSharedReportsOverflow(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	slow, fast := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = slow.Close(); _ = fast.Close() })
	require.NoError(t, slow.Add("dags"))
	require.NoError(t, fast.Add("dags"))
	backend := backends.opened[0]

	for range maxQueuedEvents + 1 {
		backend.events <- fsnotify.Event{Name: filepath.Join("dags", "a.yaml"), Op: fsnotify.Write}
		receive(t, fast.Events())
	}
	assert.ErrorIs(t, receive(t, slow.Errors()), fsnotify.ErrEventOverflow)
	assert.Empty(t, fast.Errors())

	backend.errors <- fsnotify.ErrEventOverflow
	assert.ErrorIs(t, receive(t, fast.Errors()), fsnotify.ErrEventOverflow)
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
	addErr  error
	// block, when set, holds each Add until it closes; blocked hears of it.
	block   chan struct{}
	blocked chan struct{}
	// onAdd, when set, is sent from the next Add before it returns.
	onAdd *fsnotify.Event
}

func (f *fakeBackend) Events() <-chan fsnotify.Event { return f.events }
func (f *fakeBackend) Errors() <-chan error          { return f.errors }

func (f *fakeBackend) Add(name string) error {
	f.mu.Lock()
	block, blocked := f.block, f.blocked
	f.mu.Unlock()
	if block != nil {
		blocked <- struct{}{}
		<-block
	}
	f.mu.Lock()
	f.adds = append(f.adds, name)
	onAdd, err := f.onAdd, f.addErr
	f.onAdd = nil
	f.mu.Unlock()
	if onAdd != nil {
		f.events <- *onAdd
	}
	return err
}

func (f *fakeBackend) emitOnAdd(event fsnotify.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onAdd = &event
}

func (f *fakeBackend) blockAdd(release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.block, f.blocked = release, make(chan struct{}, 1)
}

func (f *fakeBackend) waitBlocked(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	blocked := f.blocked
	f.mu.Unlock()
	receive(t, blocked)
}

func (f *fakeBackend) failAdd(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addErr = err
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

func (f *fakeBackend) added() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.adds)
}

func (f *fakeBackend) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.removes)
}

func (f *fakeBackend) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// A watcher that holds a directory under two spellings receives each event
// under both, and a symlink added again after it was pointed elsewhere is
// watched where it points now.
func TestSharedFollowsEachSpellingOfAWatcher(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	real, other := filepath.Join(root, "real"), filepath.Join(root, "other")
	link := filepath.Join(root, "link")
	require.NoError(t, os.Mkdir(real, 0o750))
	require.NoError(t, os.Mkdir(other, 0o750))
	require.NoError(t, os.Symlink(real, link))
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	w := shared.Watcher()
	t.Cleanup(func() { _ = w.Close() })
	require.NoError(t, w.Add(link))
	require.NoError(t, w.Add(real))
	backend := backends.opened[0]

	backend.events <- fsnotify.Event{Name: filepath.Join(real, "a.yaml"), Op: fsnotify.Write}
	names := []string{receive(t, w.Events()).Name, receive(t, w.Events()).Name}
	assert.ElementsMatch(t, []string{filepath.Join(link, "a.yaml"), filepath.Join(real, "a.yaml")}, names)

	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(other, link))
	require.NoError(t, w.Add(link))
	added := backend.added()
	assert.Equal(t, other, added[len(added)-1])
	backend.events <- fsnotify.Event{Name: filepath.Join(other, "b.yaml"), Op: fsnotify.Write}
	assert.Equal(t, filepath.Join(link, "b.yaml"), receive(t, w.Events()).Name)
}

// Adding a held path again reports the backend's failure, so the caller
// tries again later, and keeps the watch held.
func TestSharedReportsFailedRewatch(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	w := shared.Watcher()
	t.Cleanup(func() { _ = w.Close() })
	require.NoError(t, w.Add("dags"))
	backends.opened[0].failAdd(os.ErrNotExist)
	assert.ErrorIs(t, w.Add("dags"), os.ErrNotExist)

	// The watch held from before is kept.
	assert.Empty(t, backends.opened[0].removed())
	backends.opened[0].events <- fsnotify.Event{Name: filepath.Join("dags", "a.yaml"), Op: fsnotify.Write}
	assert.Equal(t, filepath.Join("dags", "a.yaml"), receive(t, w.Events()).Name)
}

// A watch that waits on a slow file system holds back no other watcher's
// events.
func TestSharedRoutesWhileAnAddWaits(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	stalled, healthy := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = stalled.Close(); _ = healthy.Close() })
	require.NoError(t, healthy.Add("dags"))
	backend := backends.opened[0]

	release := make(chan struct{})
	backend.blockAdd(release)
	added := make(chan error, 1)
	go func() { added <- stalled.Add("mount") }()
	backend.waitBlocked(t)

	backend.events <- fsnotify.Event{Name: filepath.Join("dags", "a.yaml"), Op: fsnotify.Write}
	assert.Equal(t, filepath.Join("dags", "a.yaml"), receive(t, healthy.Events()).Name)
	close(release)
	require.NoError(t, receive(t, added))
}

// An event that comes as soon as a watch is added, such as the removal of
// the directory, reaches the watcher that added it.
func TestSharedRoutesEventsOfANewWatch(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	w := shared.Watcher()
	t.Cleanup(func() { _ = w.Close() })
	backends.opened[0].emitOnAdd(fsnotify.Event{Name: "dags", Op: fsnotify.Remove})
	require.NoError(t, w.Add("dags"))
	assert.Equal(t, fsnotify.Event{Name: "dags", Op: fsnotify.Remove}, receive(t, w.Events()))
}

// A watch that fails part way is removed, so what it registered is not
// kept.
func TestSharedRemovesFailedWatch(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	w := shared.Watcher()
	t.Cleanup(func() { _ = w.Close() })
	backends.opened[0].failAdd(errors.New("too many open files"))
	require.Error(t, w.Add("dags"))
	assert.Equal(t, []string{"dags"}, backends.opened[0].removed())
}

// A watcher closes, as when its namespace is deleted, while another
// watcher's Add waits on a slow file system.
func TestSharedClosesWhileAnAddWaits(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	stalled, closing := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = stalled.Close() })
	require.NoError(t, closing.Add("dags"))
	backend := backends.opened[0]

	release := make(chan struct{})
	backend.blockAdd(release)
	added := make(chan error, 1)
	go func() { added <- stalled.Add("mount") }()
	backend.waitBlocked(t)

	closed := make(chan error, 1)
	go func() { closed <- closing.Close() }()
	require.NoError(t, receive(t, closed))
	close(release)
	require.NoError(t, receive(t, added))
	assert.Eventually(t, func() bool { return slices.Contains(backend.removed(), "dags") }, 5*time.Second, time.Millisecond)
}

// An Add that waits too long for another watcher's call to the underlying
// watcher gives up, so its caller is not held by another namespace's stalled
// file system.
func TestSharedAddGivesUpWhileAnotherWaits(t *testing.T) {
	t.Parallel()
	backends := &fakeBackends{}
	shared := NewShared(backends.open)
	shared.addWait = 10 * time.Millisecond
	stalled, other := shared.Watcher(), shared.Watcher()
	t.Cleanup(func() { _ = stalled.Close(); _ = other.Close() })
	backend := backends.opened[0]

	release := make(chan struct{})
	backend.blockAdd(release)
	added := make(chan error, 1)
	go func() { added <- stalled.Add("mount") }()
	backend.waitBlocked(t)

	assert.ErrorIs(t, other.Add("dags"), errSharedWatcherBusy)
	close(release)
	require.NoError(t, receive(t, added))
}
