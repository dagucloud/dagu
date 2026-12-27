// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write that waits for the shell to read, as when the program in the
// sandbox leaves its whole input window unread, ends at interrupt, so that
// the session can end.
func TestSandboxProcess_InterruptReleasesWrite(t *testing.T) {
	t.Parallel()
	box := &unreadBox{started: make(chan struct{}), full: make(chan struct{})}
	target := &sandboxTarget{sandboxes: openedSandboxes{box: box}, namespace: namespace.Namespace{Name: "default"}, name: "dev"}
	p := target.start(t.Context(), io.Discard)
	awaitClosed(t, box.started)

	written := make(chan error, 1)
	go func() {
		_, err := p.Write(make([]byte, wire.StdinWindow+wire.MaxData))
		written <- err
	}()
	// The shell got its whole window, so the rest of the write waits.
	awaitClosed(t, box.full)
	p.interrupt()

	select {
	case err := <-written:
		assert.ErrorIs(t, err, io.ErrClosedPipe)
	case <-time.After(5 * time.Second):
		t.Fatal("the write still waits after interrupt")
	}
	require.NoError(t, p.kill())
	var exit *guest.ExitError
	require.ErrorAs(t, p.wait(), &exit)
	require.NoError(t, p.close())
}

// awaitClosed fails the test when ch is not closed in time.
func awaitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel was not closed in time")
	}
}

// openedSandboxes opens box for every shell.
type openedSandboxes struct{ box Sandbox }

func (s openedSandboxes) OpenShell(context.Context, namespace.Namespace, string, string, io.Writer) (Sandbox, error) {
	return s.box, nil
}

func (s openedSandboxes) OpenSignIn(context.Context, namespace.Namespace, string, io.Writer) (Sandbox, error) {
	return s.box, nil
}

// unreadBox runs a shell that reads no input: its init grants no input
// credit, and ends the shell at a signal.
type unreadBox struct {
	started chan struct{} // closed when the shell starts
	full    chan struct{} // closed once the shell got its whole input window
}

func (b *unreadBox) StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (Shell, error) {
	host, init := net.Pipe()
	go b.serve(init)
	cmd := guest.Command(ctx, host, "/bin/sh")
	cmd.Dir, cmd.Env = "/root", vars
	cmd.Terminal, cmd.Stdin, cmd.Stdout = &size, stdin, stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

func (b *unreadBox) Close() error { return nil }

func (b *unreadBox) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r, w := wire.NewInitReader(conn), wire.NewWriter(conn)
	if _, err := r.Read(); err != nil {
		return
	}
	close(b.started)
	if w.Write(wire.Started{Pid: 2}) != nil {
		return
	}
	received := 0
	for {
		m, err := r.Read()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case wire.Stdin:
			if received += len(m); received == wire.StdinWindow {
				close(b.full)
			}
		case wire.Signal:
			_ = w.Write(wire.Exit{Signal: m.Number})
			return
		}
	}
}
