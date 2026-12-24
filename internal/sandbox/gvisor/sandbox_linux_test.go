// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"io"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestStreamBound checks that Accept gives init a stream for each request,
// waits while the sandbox holds as many streams as it allows, goes on once
// one of them closes, and ends when the sandbox does.
func TestStreamBound(t *testing.T) {
	s, fake := testSandbox(t, 2)
	accept := func() <-chan net.Conn {
		ch := make(chan net.Conn, 1)
		go func() {
			conn, err := s.Accept()
			if err != nil {
				close(ch)
				return
			}
			ch <- conn
		}()
		return ch
	}

	var streams []net.Conn
	for range cap(s.slots) {
		fake.request()
		ours, err := s.Accept()
		require.NoError(t, err)
		t.Cleanup(func() { _ = ours.Close() })
		streams = append(streams, ours)
		theirs := fake.receive()
		_, err = ours.Write([]byte("x"))
		require.NoError(t, err)
		got := make([]byte, 1)
		_, err = io.ReadFull(theirs, got)
		require.NoError(t, err)
		assert.Equal(t, "x", string(got), "init got the other end of the stream")
	}

	fake.request()
	next := accept()
	select {
	case <-next:
		t.Fatal("Accept did not wait while the sandbox held all its streams")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, streams[0].Close())
	select {
	case conn, ok := <-next:
		require.True(t, ok, "Accept failed after a stream closed")
		t.Cleanup(func() { _ = conn.Close() })
	case <-time.After(10 * time.Second):
		t.Fatal("Accept went on waiting after a stream closed")
	}
	fake.receive()

	waiting := accept()
	s.Kill()
	select {
	case conn, ok := <-waiting:
		assert.False(t, ok, "Accept returned %v after the sandbox ended", conn)
	case <-time.After(10 * time.Second):
		t.Fatal("Accept went on waiting after the sandbox ended")
	}
}

// fakeInit plays init on its end of the socket on which it asks for
// streams.
type fakeInit struct {
	t    *testing.T
	conn *net.UnixConn
}

// request asks for a stream.
func (i fakeInit) request() {
	_, err := i.conn.Write([]byte{0})
	require.NoError(i.t, err)
}

// receive returns the stream of the next answer.
func (i fakeInit) receive() net.Conn {
	oob := make([]byte, unix.CmsgSpace(4))
	_, oobn, _, _, err := i.conn.ReadMsgUnix(make([]byte, 1), oob)
	require.NoError(i.t, err)
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	require.NoError(i.t, err)
	require.Len(i.t, msgs, 1)
	fds, err := unix.ParseUnixRights(&msgs[0])
	require.NoError(i.t, err)
	require.Len(i.t, fds, 1)
	conn, err := fileConn(fds[0])
	require.NoError(i.t, err)
	i.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// testSandbox returns a sandbox that holds at most streams streams open,
// with a process in the place of runsc that runs until it is killed, and
// init on the other end of its socket.
func testSandbox(t *testing.T, streams int) (*Sandbox, fakeInit) {
	t.Helper()
	host, guest, err := hostSocket()
	require.NoError(t, err)
	conn, err := net.FileConn(guest)
	_ = guest.Close()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	s := &Sandbox{
		cfg:    Config{Log: io.Discard},
		paths:  newPaths(t.TempDir()),
		host:   host,
		slots:  make(chan struct{}, streams),
		output: &tail{max: 4 << 10},
		done:   make(chan struct{}),
		runsc:  exec.Command("sleep", "60"),
	}
	require.NoError(t, s.runsc.Start())
	go func() { s.end(s.runsc.Wait()) }()
	t.Cleanup(s.Kill)
	return s, fakeInit{t: t, conn: conn.(*net.UnixConn)}
}
