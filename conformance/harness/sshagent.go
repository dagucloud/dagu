// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh/agent"
)

// StartSSHAgent serves an ssh-agent holding keys, private keys such as an
// ed25519.PrivateKey, and points SSH_AUTH_SOCK at it until the test ends. It
// returns the agent's socket.
func StartSSHAgent(t *testing.T, keys ...any) string {
	t.Helper()
	keyring := agent.NewKeyring()
	for _, key := range keys {
		if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			t.Fatalf("adding a key to the agent: %v", err)
		}
	}
	return serveAgentSocket(t, func(conn net.Conn) {
		_ = agent.ServeAgent(keyring, conn)
	})
}

// StartSilentSSHAgent serves an ssh-agent that accepts connections and never
// answers, as one waiting for a person to approve a request does, and points
// SSH_AUTH_SOCK at it until the test ends. It returns the agent's socket.
func StartSilentSSHAgent(t *testing.T) string {
	t.Helper()
	return serveAgentSocket(t, func(conn net.Conn) {
		_, _ = io.Copy(io.Discard, conn)
	})
}

// serveAgentSocket listens on a new socket that SSH_AUTH_SOCK names, and
// calls serve for each connection, closing the connection when serve returns
// or the test ends. It returns the socket.
func serveAgentSocket(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	// A short directory keeps the socket path within the platform's limit.
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatalf("creating the agent's directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listening for the agent: %v", err)
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
	)
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			wg.Go(func() {
				serve(conn)
				_ = conn.Close()
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	t.Setenv("SSH_AUTH_SOCK", socket)
	return socket
}
