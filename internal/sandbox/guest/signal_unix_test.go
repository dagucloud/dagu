// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package guest_test

import (
	"context"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// TestSignal sends signals by their numbers in Linux, which differ from
// those of some hosts.
func TestSignal(t *testing.T) {
	t.Parallel()

	cmd, init := session(t, context.Background(), "sleep", "60")
	cmd.Terminal = &guest.TerminalSize{Rows: 24, Cols: 80}
	go init.start()
	require.NoError(t, cmd.Start())
	assert.Equal(t, wire.CloseStdin{}, init.read())

	go func() {
		assert.NoError(t, cmd.Signal(syscall.SIGUSR1))
		assert.NoError(t, cmd.Signal(syscall.SIGTERM))
		assert.NoError(t, cmd.Resize(guest.TerminalSize{Rows: 40, Cols: 100}))
	}()
	assert.Equal(t, wire.Signal{Number: 10}, init.read())
	assert.Equal(t, wire.Signal{Number: 15}, init.read())
	assert.Equal(t, wire.Resize{Rows: 40, Cols: 100}, init.read())
	init.send(wire.Exit{Signal: 15})

	err := cmd.Wait()
	var exitErr *guest.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, guest.ExitError{Code: -1, Signal: "SIGTERM", SignalNumber: 15}, *exitErr)
	assert.ErrorIs(t, cmd.Signal(syscall.SIGTERM), os.ErrProcessDone)
}

// TestSignalAfterExit sends a signal from the writer of the output, after
// init reported the end of the command and closed the stream, before the
// host read the report.
func TestSignalAfterExit(t *testing.T) {
	t.Parallel()

	// A socket keeps what init sent after init closed it.
	host, initEnd := socketPair(t)
	cmd := guest.Command(context.Background(), host, "true")
	cmd.Dir = "/work"
	closed := make(chan struct{})
	signalled := make(chan error, 1)
	cmd.Stdout = writerFunc(func(p []byte) (int, error) {
		<-closed
		signalled <- cmd.Signal(syscall.SIGTERM)
		return len(p), nil
	})
	init := wire.NewWriter(initEnd)
	go func() {
		defer close(closed)
		_, _ = wire.NewInitReader(initEnd).Read()
		assert.NoError(t, init.Write(wire.Started{Pid: 2}))
		assert.NoError(t, init.Write(wire.Stdout("output")))
		assert.NoError(t, init.Write(wire.Exit{}))
		assert.NoError(t, initEnd.Close())
	}()
	require.NoError(t, cmd.Start())
	select {
	case err := <-signalled:
		assert.ErrorIs(t, err, os.ErrProcessDone)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "Signal waits for the writer that called it")
	}
	assert.NoError(t, cmd.Wait())
}

// socketPair returns the two ends of a Unix socket.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	var ends [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socket")
		ends[i], err = net.FileConn(f)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		t.Cleanup(func() { _ = ends[i].Close() })
	}
	return ends[0], ends[1]
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
