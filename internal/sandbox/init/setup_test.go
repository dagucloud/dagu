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
	"fmt"
	"io"
	"os"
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

// catSetup returns a setup of the name that reads its input until end
// closes it, and then exits with 0.
func catSetup(t *testing.T, name string) (cmd *guest.Cmd, end func()) {
	t.Helper()
	cmd, _ = setup(t, context.Background(), name, "cat")
	stdin, input := io.Pipe()
	cmd.Stdin = stdin
	// A test that failed leaves no setup that holds the turn.
	t.Cleanup(func() { _ = input.Close() })
	return cmd, func() { require.NoError(t, input.Close()) }
}

// holdTurn starts a setup of the name that holds the turn until the
// returned function ends it with 0.
func holdTurn(t *testing.T, name string) func() {
	t.Helper()
	cmd, end := catSetup(t, name)
	require.NoError(t, cmd.Start())
	return func() {
		end()
		require.NoError(t, cmd.Wait())
	}
}

// queue starts a setup of the name that waits for the turn, and returns
// how its run ends, and the end of its input. Once it runs, it sends label
// to started.
func queue(t *testing.T, name, label string, started chan<- string) (<-chan error, func()) {
	t.Helper()
	cmd, end := catSetup(t, name)
	waits := make(chan struct{})
	cmd.Waiting = func() { close(waits) }
	cmd.Started = func() { started <- label }
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	<-waits
	return done, end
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

// TestSetupWaits checks that one setup runs at a time, in the order in
// which they came, and that a setup waits while another runs, and says so.
// A setup whose name the sandbox recorded waits for none, also when it came
// after a setup of another name.
func TestSetupWaits(t *testing.T) {
	ran := newSetupName()
	cmd, _ := setup(t, context.Background(), ran, "true")
	require.NoError(t, cmd.Run())

	held := newSetupName()
	endHeld := holdTurn(t, held)

	cmd, _ = setup(t, context.Background(), ran, "true")
	cmd.Waiting = func() { t.Error("a setup that ran before waited") }
	assert.ErrorIs(t, cmd.Run(), guest.ErrSetupDone)

	started := make(chan string, 3)
	first, endFirst := queue(t, newSetupName(), "first", started)
	same, _ := queue(t, held, "same", started)
	last, endLast := queue(t, newSetupName(), "last", started)

	endHeld()
	// The first setup holds the turn while the one of the recorded name
	// ends.
	assert.ErrorIs(t, <-same, guest.ErrSetupDone)
	assert.Equal(t, "first", <-started)
	endFirst()
	require.NoError(t, <-first)
	assert.Equal(t, "last", <-started)
	endLast()
	require.NoError(t, <-last)
}

// TestSetupNotRecorded checks that the host hears why init could not record
// a setup that exited with 0, after its output, and that the setup runs
// again.
func TestSetupNotRecorded(t *testing.T) {
	dir := testServer.setups.dir
	name := newSetupName()
	// The setup leaves a file where init keeps the records.
	cmd, out := setup(t, context.Background(), name, fmt.Sprintf("echo ran; rm -r %[1]s; touch %[1]s", dir))
	cmd.NotRecorded = func(reason string) { _, _ = fmt.Fprintf(out, "not recorded: %s\n", reason) }
	require.NoError(t, cmd.Run())
	assert.Equal(t, fmt.Sprintf("ran\nnot recorded: mkdir %s: not a directory\n", dir), out.String())

	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.Mkdir(dir, 0o700))
	cmd, out = setup(t, context.Background(), name, "echo again")
	require.NoError(t, cmd.Run())
	assert.Equal(t, "again\n", out.String())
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
