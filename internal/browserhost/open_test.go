// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package browserhost_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/stretchr/testify/require"
)

// slotWait bounds how long a test waits for a slot that should come free.
const slotWait = 10 * time.Second

func TestTakeSlotWithoutLimitNeverWaits(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for range 3 {
		slot, err := browserhost.TakeSlot(context.Background(), dir, 0, func() { t.Error("waited without a limit") }, nil)
		require.NoError(t, err)
		require.Nil(t, slot)
	}
}

func TestTakeSlotWaitsUntilAnOpenBrowserReleasesIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), slotWait)
	defer cancel()
	first, err := browserhost.TakeSlot(ctx, dir, 1, nil, nil)
	require.NoError(t, err)

	waiting := make(chan struct{})
	taken := make(chan error, 1)
	go func() {
		slot, err := browserhost.TakeSlot(ctx, dir, 1, func() { close(waiting) }, nil)
		slot.Release()
		taken <- err
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("the second browser did not wait for the first")
	}
	first.Release()
	require.NoError(t, <-taken)
}

// A wait for a slot ends with the error stop reports, however many times
// it looked before.
func TestTakeSlotEndsWaitWhenStopReports(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), slotWait)
	defer cancel()
	first, err := browserhost.TakeSlot(ctx, dir, 1, nil, nil)
	require.NoError(t, err)
	defer first.Release()

	looks := 0
	stopped := errors.New("the slots are kept by the run itself")
	_, err = browserhost.TakeSlot(ctx, dir, 1, nil, func() error {
		looks++
		if looks < 2 {
			return nil
		}
		return stopped
	})
	require.ErrorIs(t, err, stopped)
	require.Equal(t, 2, looks)
}

// A browser left open after its step keeps its slot until its process exits.
func TestTakeSlotCountsABrowserUntilItsProcessExits(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pid, _, exited := startHungBrowserProcess(t)
	slot, err := browserhost.TakeSlot(context.Background(), dir, 1, nil, nil)
	require.NoError(t, err)
	startedAt, _ := procutil.StartTime(pid)
	require.NoError(t, slot.Hold(pid, startedAt))

	// The wait for a slot begins only once the slot was found taken.
	busy, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = browserhost.TakeSlot(busy, dir, 1, cancel, nil)
	require.ErrorIs(t, err, context.Canceled)

	process, err := os.FindProcess(pid)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	<-exited
	free, cancel := context.WithTimeout(context.Background(), slotWait)
	defer cancel()
	next, err := browserhost.TakeSlot(free, dir, 1, nil, nil)
	require.NoError(t, err)
	next.Release()
}
