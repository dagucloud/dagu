// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A command saves its session before its process exits, so a reaper that
// read the session while the command ran can find that command gone. It must
// not take the session's lock to look again, since the next command would
// find the session busy. The record is a named pipe, so the test decides what
// each read of it returns and when.
func TestRetireAbandonedStaleRecord(t *testing.T) {
	t.Parallel()

	const id = "ab2cd3ef4g"
	store := NewInteractiveStore(t.TempDir())
	path := store.path(id)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, syscall.Mkfifo(path, 0o600))

	type result struct {
		retired bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		retired, err := RetireAbandoned(context.Background(), store, id, time.Now())
		done <- result{retired, err}
	}()

	first := readerOf(t, path)
	// The next read opens a pipe of its own.
	next := path + ".next"
	require.NoError(t, syscall.Mkfifo(next, 0o600))
	require.NoError(t, os.Rename(next, path))
	send(t, first, Record{ID: id, State: StateRunning, OwnerPID: 1 << 30})

	second := readerOf(t, path)
	lock := store.SessionLock(id)
	require.NoError(t, lock.TryLock(), "a command starting while the reaper reads the session again finds it busy")
	require.NoError(t, lock.Unlock())
	send(t, second, Record{ID: id, State: StateInteractive, Deadline: time.Now().Add(time.Minute)})

	select {
	case got := <-done:
		require.NoError(t, got.err)
		assert.False(t, got.retired)
	case <-time.After(10 * time.Second):
		t.Fatal("RetireAbandoned did not return")
	}
}

// A step that keeps its browser for an answer saves its record before its
// process exits, so a sweep that listed the record while the step ran can
// find that step gone. It must not close the browser the step kept.
func TestSweepStaleRecord(t *testing.T) {
	t.Parallel()

	store := NewStore(t.TempDir())
	kept := Record{ID: "ab2cd3ef4g", State: StateDetached, Deadline: time.Now().Add(time.Hour), ExtensionDir: t.TempDir()}
	path := store.path(kept.ID)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, syscall.Mkfifo(path, 0o600))

	done := make(chan error, 1)
	go func() { done <- Sweep(context.Background(), store, time.Now(), nil) }()

	listed := readerOf(t, path)
	// Reads after the listing see the record the step saved.
	require.NoError(t, store.Save(kept))
	running := kept
	running.State, running.OwnerPID = StateRunning, 1<<30
	send(t, listed, running)

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Sweep did not return")
	}
	got, err := store.Load(kept.ID)
	require.NoError(t, err, "the sweep released the browser the step kept")
	assert.Equal(t, StateDetached, got.State)
	assert.DirExists(t, kept.ExtensionDir)
}

// readerOf waits until something opens the named pipe at path to read it,
// and returns the pipe's write end.
func readerOf(t *testing.T, path string) *os.File {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		// Opening a pipe to write without blocking fails until it has a reader.
		w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			t.Cleanup(func() { _ = w.Close() })
			return w
		}
		require.True(t, errors.Is(err, syscall.ENXIO), err)
		require.True(t, time.Now().Before(deadline), "nothing read %s", path)
		time.Sleep(time.Millisecond)
	}
}

// send writes record to the reader of w and closes w.
func send(t *testing.T, w *os.File, record Record) {
	t.Helper()
	data, err := json.Marshal(record)
	require.NoError(t, err)
	_, err = w.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Close())
}
