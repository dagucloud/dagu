// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"io"
	"log"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// TestStreamBound checks that the owner takes no stream of init while it
// handles maxStreams, takes the next once one of them closes, does not
// count the session streams that wait for commands, and stops when the
// sandbox ends.
func TestStreamBound(t *testing.T) {
	m := &streamMachine{t: t, streams: make(chan net.Conn), done: make(chan struct{})}
	idle := make(chan net.Conn, maxStreams)
	o := &owner{log: log.New(io.Discard, "", 0)}
	ended := make(chan struct{})
	go func() {
		o.acceptStreams(m, idle, egress.New(sandbox.Network{}))
		close(ended)
	}()

	// A stream whose hello has not come holds its place.
	silent := make([]net.Conn, maxStreams)
	for i := range silent {
		silent[i] = m.open()
	}
	ours, theirs := net.Pipe()
	t.Cleanup(func() { _ = theirs.Close() })
	select {
	case m.streams <- ours:
		t.Fatal("the owner took a stream while it handled maxStreams")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, silent[0].Close())
	select {
	case m.streams <- ours:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner took no stream after one closed")
	}
	for _, conn := range silent[1:] {
		require.NoError(t, conn.Close())
	}

	// Session streams that wait for commands hold no place, so the owner
	// takes more than maxStreams of them.
	require.NoError(t, wire.WriteHello(theirs, wire.KindSession))
	for range maxStreams {
		require.NoError(t, wire.WriteHello(m.open(), wire.KindSession))
	}
	m.open()

	close(m.done)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner went on taking streams after the sandbox ended")
	}
}

// streamMachine is a sandbox whose init opens the streams of the test. Its
// methods other than Accept and Done are not implemented.
type streamMachine struct {
	machine
	t       *testing.T
	streams chan net.Conn
	done    chan struct{}
}

func (m *streamMachine) Accept() (net.Conn, error) {
	select {
	case conn := <-m.streams:
		return conn, nil
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *streamMachine) Done() <-chan struct{} { return m.done }

// open opens a stream once the owner takes one, and returns the end of
// init.
func (m *streamMachine) open() net.Conn {
	m.t.Helper()
	ours, theirs := net.Pipe()
	m.t.Cleanup(func() { _ = theirs.Close() })
	select {
	case m.streams <- ours:
	case <-time.After(5 * time.Second):
		m.t.Fatal("the owner took no stream")
	}
	return theirs
}
