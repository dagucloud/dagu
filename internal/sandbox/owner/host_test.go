// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner_test

import (
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// The build of the tests for Linux runs as a program in a sandbox in these
// modes.
const (
	// dialMode runs the test binary as a program in a sandbox that
	// connects to a Unix socket.
	dialMode = "sandbox-test-dial"
	// serveMode runs the test binary as a program in a sandbox that
	// listens on a Unix socket.
	serveMode = "sandbox-test-serve"
	// takeMode runs the test binary as a program in a sandbox that tries
	// to take the descriptors of init.
	takeMode = "sandbox-test-take"
)

// serveHost listens on the Unix socket addr of the host, a path or, on
// Linux, an abstract name after @, and counts the connections that it takes
// in conns.
func serveHost(t *testing.T, addr string, conns *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("unix", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			_ = conn.Close()
		}
	}()
}

// hostPipe makes a named pipe at path, and holds it open both ways with a
// line in it, for a reader in a sandbox.
func hostPipe(t *testing.T, path string) *os.File {
	t.Helper()
	require.NoError(t, unix.Mkfifo(path, 0o600))
	pipe, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pipe.Close() })
	_, err = pipe.WriteString("host\n")
	require.NoError(t, err)
	return pipe
}
