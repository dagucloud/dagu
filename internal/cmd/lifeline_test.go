// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/stretchr/testify/require"
)

// The desktop service closes admission before its services see their
// context end, when its lifeline ends and when a signal arrives. What the
// lifeline carries ends nothing.
func TestCloseAdmissionFirst(t *testing.T) {
	t.Parallel()

	t.Run("LifelineEnds", func(t *testing.T) {
		t.Parallel()
		reader, writer := io.Pipe()
		gate := new(intake.Gate)
		stopping, unwatch := watchStop(t.Context(), watchLifeline(reader))
		t.Cleanup(unwatch)
		ctx := closeAdmissionFirst(t.Context(), stopping, gate)

		_, err := writer.Write([]byte("anything\n"))
		require.NoError(t, err)
		_, closed := gate.Closed()
		require.False(t, closed)
		require.NoError(t, writer.Close())

		awaitDone(t, ctx)
		require.ErrorIs(t, context.Cause(ctx), errLifelineClosed)
		reason, closed := gate.Closed()
		require.True(t, closed)
		require.Equal(t, admissionClosedMessage, reason)
	})

	t.Run("SignalArrives", func(t *testing.T) {
		t.Parallel()
		stopping, cancel := context.WithCancelCause(t.Context())
		gate := new(intake.Gate)
		ctx := closeAdmissionFirst(t.Context(), stopping, gate)

		signaled := errors.New("signaled")
		cancel(signaled)

		awaitDone(t, ctx)
		require.ErrorIs(t, context.Cause(ctx), signaled)
		_, closed := gate.Closed()
		require.True(t, closed)
	})
}

// A lifeline that closes while the desktop service waits to start, as for
// the profile's locks, ends the wait, and the service exits cleanly; a wait
// that fails for another reason keeps its error.
func TestWatchStopEndsWithLifeline(t *testing.T) {
	t.Parallel()
	reader, writer := io.Pipe()
	ctx, unwatch := watchStop(t.Context(), watchLifeline(reader))
	defer unwatch()
	failed := errors.New("lock failed")
	require.ErrorIs(t, startError(ctx, failed), failed)

	require.NoError(t, writer.Close())

	awaitDone(t, ctx)
	require.ErrorIs(t, startError(ctx, ctx.Err()), errStoppedStarting)
}

func awaitDone(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the context did not end")
	}
}
