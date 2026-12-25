// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package guesttest helps test code that runs commands in a sandbox with
// package guest. The test plays init.
package guesttest

import (
	"context"
	"net"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// Init is the side of init of the session stream of a command.
type Init struct {
	conn net.Conn
	r    *wire.Reader
	w    *wire.Writer
}

// Session returns a command of a sandbox that runs name with arg in /, with
// the context ctx, and its init.
func Session(t testing.TB, ctx context.Context, name string, arg ...string) (*guest.Cmd, *Init) {
	t.Helper()
	host, init := net.Pipe()
	t.Cleanup(func() { _ = init.Close() })
	cmd := guest.Command(ctx, host, name, arg...)
	cmd.Dir = "/"
	return cmd, &Init{conn: init, r: wire.NewInitReader(init), w: wire.NewWriter(init)}
}

// Next returns the next message of the host, or an error once the host
// closed the stream.
func (i *Init) Next() (wire.Message, error) {
	return i.r.Read()
}

// Send sends m to the host.
func (i *Init) Send(m wire.Message) error {
	return i.w.Write(m)
}

// Close closes the stream, as when the sandbox ends.
func (i *Init) Close() error {
	return i.conn.Close()
}

// SilentInit is an init that reads what the host sends, and answers
// nothing.
type SilentInit struct {
	// Started is closed once init read the start of the command.
	Started <-chan struct{}
	// Closed is closed once the host closed the stream.
	Closed <-chan struct{}
}

// Unanswered returns a command of a sandbox with the context ctx, whose
// init never answers its start.
func Unanswered(t testing.TB, ctx context.Context) (*guest.Cmd, SilentInit) {
	t.Helper()
	cmd, init := Session(t, ctx, "sleep", "60")
	started, closed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(closed)
		if _, err := init.Next(); err != nil {
			return
		}
		close(started)
		for {
			if _, err := init.Next(); err != nil {
				return
			}
		}
	}()
	return cmd, SilentInit{Started: started, Closed: closed}
}
