// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owners that wait for a place take the places that come free in the
// order in which they came, and an owner that ended, as one killed, holds
// none.
func TestTakeSlot(t *testing.T) {
	host := tempDir(t)
	running := filepath.Join(host, runningDir)
	require.NoError(t, os.MkdirAll(running, dirMode))
	// The file of an owner that was killed, whose lock nobody holds.
	require.NoError(t, os.WriteFile(filepath.Join(running, key("killed")), []byte("killed"), fileMode))
	ctx := t.Context()
	a, err := takePlace(ctx, host, "a", one, nil)
	require.NoError(t, err)

	// A wait canceled after it took a turn returns the cancel alone, which
	// the owner does not report.
	canceled, cancel := context.WithCancel(ctx)
	_, err = takePlace(canceled, host, "b", one, func(int) { cancel() })
	require.Equal(t, context.Canceled, err)

	took := map[string]chan *Place{"c": make(chan *Place, 1), "d": make(chan *Place, 1)}
	waits := make(chan struct{}, 2)
	wait := func(dir string) {
		go func() {
			slot, err := takePlace(ctx, host, dir, one, func(int) { waits <- struct{}{} })
			assert.NoError(t, err)
			took[dir] <- slot
		}()
		receive(t, waits)
	}
	wait("c")
	wait("d")

	require.NoError(t, a.Release())
	c := receive(t, took["c"])
	select {
	case <-took["d"]:
		t.Fatal("a later owner took the place")
	case <-time.After(3 * slotPoll):
	}
	require.NoError(t, c.Release())
	require.NoError(t, receive(t, took["d"]).Release())
	entries, err := os.ReadDir(filepath.Join(host, waitingDir))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A wait for a place reads sandbox.max_running at each look: once it is
// larger, the wait takes a place while the other sandbox still runs.
func TestSlotLimitRises(t *testing.T) {
	host := tempDir(t)
	a, err := takePlace(t.Context(), host, "a", one, nil)
	require.NoError(t, err)
	defer func() { _ = a.Release() }()
	var limit atomic.Int64
	limit.Store(1)
	waits, took := make(chan int, 1), make(chan *Place, 1)
	go func() {
		slot, err := takePlace(t.Context(), host, "b", func() int { return int(limit.Load()) }, func(n int) { waits <- n })
		assert.NoError(t, err)
		took <- slot
	}()
	require.Equal(t, 1, receive(t, waits))
	limit.Store(2)
	require.NoError(t, receive(t, took).Release())
}

// one is a limit of one sandbox that runs.
func one() int { return 1 }

// takePlace takes a place for the sandbox in dir of host, and asks no
// sandbox that runs to stop, as for folders in which no owner listens.
func takePlace(ctx context.Context, host, dir string, limit func() int, wait func(limit int)) (*Place, error) {
	return Host{Dir: host}.TakePlace(ctx, Box{Dir: dir}, limit, wait, func([]Box) Box { return Box{} })
}
