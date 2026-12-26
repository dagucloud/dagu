// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// newSetupName returns the name of a setup that no other test uses.
func newSetupName() string {
	sum := sha256.Sum256([]byte(rand.Text()))
	return hex.EncodeToString(sum[:])
}

// setup returns a setup of the name that runs script, and the buffer of its
// output.
func setup(t *testing.T, ctx context.Context, name, script string) (*guest.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := command(t, ctx, "sh", "-c", script)
	cmd.Setup = name
	var out bytes.Buffer
	cmd.Stdout = &out
	return cmd, &out
}

// holdTurn starts a setup of the name that holds the turn until the
// returned function ends it with 0.
func holdTurn(t *testing.T, name string) func() {
	t.Helper()
	cmd, _ := setup(t, context.Background(), name, "cat")
	stdin, input := io.Pipe()
	cmd.Stdin = stdin
	require.NoError(t, cmd.Start())
	return func() {
		require.NoError(t, input.Close())
		require.NoError(t, cmd.Wait())
	}
}

// TestSetupRunsOnce checks that a setup that exits with 0 does not run
// again, and that one that fails does.
func TestSetupRunsOnce(t *testing.T) {
	name, failing := newSetupName(), newSetupName()

	cmd, out := setup(t, context.Background(), name, "echo ran")
	require.NoError(t, cmd.Run())
	assert.Equal(t, "ran\n", out.String())
	cmd, out = setup(t, context.Background(), name, "echo again")
	assert.ErrorIs(t, cmd.Run(), guest.ErrSetupDone)
	assert.Empty(t, out.String())

	for range 2 {
		cmd, out = setup(t, context.Background(), failing, "echo failed; exit 3")
		assert.EqualError(t, cmd.Run(), "exit status 3")
		assert.Equal(t, "failed\n", out.String())
	}
}

// TestSetupWaits checks that one setup runs at a time: a setup waits while
// another runs, and says so, and then runs, unless the one that ran was of
// its name. A setup that ran before waits for none.
func TestSetupWaits(t *testing.T) {
	ran := newSetupName()
	cmd, _ := setup(t, context.Background(), ran, "true")
	require.NoError(t, cmd.Run())

	held := newSetupName()
	release := holdTurn(t, held)

	cmd, _ = setup(t, context.Background(), ran, "true")
	cmd.Waiting = func() { t.Error("a setup that ran before waited") }
	assert.ErrorIs(t, cmd.Run(), guest.ErrSetupDone)

	// waiter starts a setup that waits, and returns how its run ended.
	waiter := func(name, script string) (<-chan error, *bytes.Buffer) {
		cmd, out := setup(t, context.Background(), name, script)
		waits := make(chan struct{})
		cmd.Waiting = func() { close(waits) }
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		<-waits
		return done, out
	}
	same, _ := waiter(held, "echo same")
	other, out := waiter(newSetupName(), "echo other")

	release()
	assert.ErrorIs(t, <-same, guest.ErrSetupDone)
	require.NoError(t, <-other)
	assert.Equal(t, "other\n", out.String())
}

// TestSetupEnds checks that a setup whose host went away, while it waited
// or while it ran, leaves the turn to the next one, and no record.
func TestSetupEnds(t *testing.T) {
	release := holdTurn(t, newSetupName())
	waited := newSetupName()
	ctx, cancel := context.WithCancel(context.Background())
	cmd, _ := setup(t, ctx, waited, "exec sleep 1000")
	waits := make(chan struct{})
	cmd.Waiting = func() { close(waits) }
	done := make(chan error, 1)
	go func() { done <- cmd.Start() }()
	<-waits
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
	release()

	ran := newSetupName()
	ctx, cancel = context.WithCancel(context.Background())
	cmd, _ = setup(t, ctx, ran, "exec sleep 1000")
	require.NoError(t, cmd.Start())
	cancel()
	assert.EqualError(t, cmd.Wait(), "signal: SIGKILL")

	for _, name := range []string{waited, ran} {
		cmd, out := setup(t, context.Background(), name, "echo ran")
		require.NoError(t, cmd.Run())
		assert.Equal(t, "ran\n", out.String())
	}
}
