// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package desktop

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A connection whose peer runs as another account is closed before the
// server reads it. The listener here expects another user ID, since a test
// cannot connect as another account.
func TestPeerListenerClosesOtherAccount(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "s.sock")
	inner, err := net.Listen("unix", path)
	require.NoError(t, err)
	listener := &peerListener{Listener: inner, ctx: t.Context(), uid: os.Geteuid() + 1}
	t.Cleanup(func() { _ = listener.Close() })
	// An accepted connection would get a byte before it closes.
	go func() {
		if conn, err := listener.Accept(); err == nil {
			_, _ = conn.Write([]byte("x"))
			_ = conn.Close()
		}
	}()

	conn, err := net.Dial("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	_, err = conn.Read(make([]byte, 1))

	require.ErrorIs(t, err, io.EOF)
}

// A client refuses a server of another account before it sends anything.
// The check here expects another user ID, since a test cannot serve as
// another account.
func TestCheckServerUIDOtherAccount(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "s.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	conn, err := net.Dial("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	err = checkServerUID(conn, path, os.Geteuid()+1)

	var account *SocketAccountError
	require.ErrorAs(t, err, &account)
	require.EqualError(t, err, "The local socket "+path+" belongs to another account")
}
