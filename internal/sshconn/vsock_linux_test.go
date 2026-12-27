// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mdlayher/socket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// loopbackHost is the vsock address of the machine itself, which the
// vsock_loopback kernel module serves.
var loopbackHost = "vsock/" + strconv.Itoa(unix.VMADDR_CID_LOCAL)

// listenVsock listens on a free vsock port and passes each connection to
// serve. It skips the test when the kernel has no loopback vsock.
func listenVsock(t *testing.T, serve func(*vsockConn)) (port string) {
	t.Helper()

	listener, err := socket.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0, "vsock", nil)
	if errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EPERM) {
		t.Skipf("vsock socket creation is unavailable to the test process: %v", err)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	require.NoError(t, listener.Bind(&unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: unix.VMADDR_PORT_ANY}))
	require.NoError(t, listener.Listen(unix.SOMAXCONN))
	bound, err := listener.Getsockname()
	require.NoError(t, err)
	vmPort := bound.(*unix.SockaddrVM).Port

	go func() {
		for {
			conn, _, err := listener.Accept(context.Background(), 0)
			if err != nil {
				return
			}
			go serve(&vsockConn{Conn: conn})
		}
	}()

	probe, err := dialVsock(context.Background(), unix.VMADDR_CID_LOCAL, vmPort)
	if errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENETUNREACH) {
		t.Skipf("the kernel has no loopback vsock (vsock_loopback is not loaded): %v", err)
	}
	require.NoError(t, err)
	require.NoError(t, probe.Close())
	return strconv.FormatUint(uint64(vmPort), 10)
}

// A vsock host is dialed over AF_VSOCK, and its host key is checked as a TCP
// host's is: against known_hosts, or against its node's keys.
func TestVsockDial(t *testing.T) {
	t.Parallel()

	hostKey := newEd25519Signer(t)
	config := &gossh.ServerConfig{
		PasswordCallback: func(meta gossh.ConnMetadata, password []byte) (*gossh.Permissions, error) {
			if meta.User() == testUser && string(password) == testPassword {
				return nil, nil
			}
			return nil, errors.New("password rejected")
		},
	}
	config.AddHostKey(hostKey)
	port := listenVsock(t, func(conn *vsockConn) { serveHandshake(conn, config) })

	knownHosts := func(t *testing.T, key gossh.PublicKey) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "known_hosts")
		line := knownhosts.Line([]string{loopbackHost + ":" + port}, key)
		require.NoError(t, os.WriteFile(path, []byte(line+"\n"), 0o600))
		return path
	}

	t.Run("KnownHosts", func(t *testing.T) {
		t.Parallel()
		err := connect(t, &Config{
			Host: loopbackHost, Port: port,
			StrictHostKey: true, KnownHostFile: knownHosts(t, hostKey.PublicKey()),
		})
		require.NoError(t, err)
	})

	t.Run("KnownHostsOtherKey", func(t *testing.T) {
		t.Parallel()
		err := connect(t, &Config{
			Host: loopbackHost, Port: port,
			StrictHostKey: true, KnownHostFile: knownHosts(t, newPublicKey(t)),
		})
		keyErr, ok := errors.AsType[*knownhosts.KeyError](err)
		require.True(t, ok, "want a known_hosts key error, got %v", err)
		assert.NotEmpty(t, keyErr.Want)
	})

	t.Run("NodeHostKey", func(t *testing.T) {
		t.Parallel()
		cfg := nodeConfig(port, trustedKeys{"web01": hostKey.PublicKey()})
		cfg.Host = loopbackHost
		test, err := TestConnection(context.Background(), cfg)
		// The server runs no command, so the test fails after the handshake.
		require.ErrorContains(t, err, "running true")
		assert.Equal(t, gossh.FingerprintSHA256(hostKey.PublicKey()), test.Fingerprint)

		key, err := FindHostKey(context.Background(), cfg, test.Fingerprint)
		require.NoError(t, err)
		assert.Equal(t, hostKey.PublicKey().Marshal(), key.Marshal())
	})
}

// Canceling the context ends a handshake with a vsock server that never
// answers.
func TestVsockDialCanceled(t *testing.T) {
	t.Parallel()

	port := listenVsock(t, func(conn *vsockConn) {
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(io.Discard, conn)
	})
	client, err := NewClient(context.Background(), &Config{
		Host: loopbackHost, Port: port,
		User: testUser, SSHAuth: ir.SSHAuth{Password: testPassword},
		Timeout: time.Minute,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = client.Dial(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 10*time.Second)
}

type fakeCloser struct {
	once   sync.Once
	closed chan struct{}
}

func newFakeCloser() *fakeCloser {
	return &fakeCloser{closed: make(chan struct{})}
}

func (f *fakeCloser) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// Parent cancellation interrupts a pending connect even when the context also
// carries a longer deadline, while timeout expiration still reports
// context.DeadlineExceeded.
func TestVsockConnectCancelBeforeDeadline(t *testing.T) {
	t.Parallel()

	t.Run("ParentCanceledBeforeDeadline", func(t *testing.T) {
		t.Parallel()
		parent, cancelParent := context.WithCancel(context.Background())
		ctx, cancelTimeout := context.WithTimeout(parent, time.Minute)
		defer cancelTimeout()

		conn := newFakeCloser()
		started := make(chan struct{})
		go func() {
			<-started
			cancelParent()
		}()

		start := time.Now()
		err := connectWithCancel(ctx, conn, func(context.Context) error {
			close(started)
			// Simulate mdlayher/socket v0.5.0 waiting on the socket poller
			// without watching ctx.Done() when a deadline is set.
			<-conn.closed
			return errors.New("use of closed file")
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(start), 5*time.Second)
	})

	t.Run("DeadlineExceeded", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()

		conn := newFakeCloser()
		err := connectWithCancel(ctx, conn, func(context.Context) error {
			<-conn.closed
			return errors.New("i/o timeout")
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("SuccessLeavesConnOpen", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		conn := newFakeCloser()
		err := connectWithCancel(ctx, conn, func(context.Context) error {
			return nil
		})
		require.NoError(t, err)
		select {
		case <-conn.closed:
			t.Fatal("conn was closed on successful connect")
		default:
		}
	})

	t.Run("ConnectErrorClosesConn", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		conn := newFakeCloser()
		want := errors.New("connection refused")
		err := connectWithCancel(ctx, conn, func(context.Context) error {
			return want
		})
		require.ErrorIs(t, err, want)
		select {
		case <-conn.closed:
		default:
			t.Fatal("conn was not closed on connect error")
		}
	})
}
