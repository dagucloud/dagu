// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoveStopsWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(path, []byte("queue: test\n"), 0600))
	item, err := newItemToWatch(path)
	require.NoError(t, err)
	watcher := NewPollingWatcher(time.Hour).(*filePoller)
	stop := make(chan struct{})
	watcher.watches = map[string]chan struct{}{path: stop}
	done := make(chan struct{})
	go func() { defer close(done); watcher.watch(item, stop) }()
	t.Cleanup(func() { require.NoError(t, watcher.Close()); <-done })
	require.NoError(t, watcher.Remove(path))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("removed watch kept running")
	}
	// A replacement directory must be able to establish a fresh watch.
	require.NoError(t, watcher.Add(path))
}

// Adding a path already watched succeeds and keeps the one watch, as for
// an event watcher, so a caller that watches its paths again after a
// failure is not refused.
func TestPollerAddsAWatchedPathAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	watcher := NewPollingWatcher(time.Hour)
	t.Cleanup(func() { _ = watcher.Close() })
	require.NoError(t, watcher.Add(dir))
	require.NoError(t, watcher.Add(dir))
	require.NoError(t, watcher.Remove(dir))
	assert.Error(t, watcher.Remove(dir), "one watch, removed once")
}
