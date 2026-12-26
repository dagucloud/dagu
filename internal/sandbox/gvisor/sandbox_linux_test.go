// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// TestStream checks that Accept gives init the other end of the stream
// that it asked for, as the *net.UnixConn itself: package net splices a
// TCP connection only to and from that type, so that egress carries the
// bytes of a network stream in the kernel.
func TestStream(t *testing.T) {
	s, fake := testSandbox(t)
	fake.request()
	ours, err := s.Accept()
	require.NoError(t, err)
	t.Cleanup(func() { _ = ours.Close() })
	require.IsType(t, (*net.UnixConn)(nil), ours)
	theirs := fake.receive()
	_, err = ours.Write([]byte("x"))
	require.NoError(t, err)
	got := make([]byte, 1)
	_, err = io.ReadFull(theirs, got)
	require.NoError(t, err)
	assert.Equal(t, "x", string(got), "init got the other end of the stream")
}

// TestUsageBehindLink checks that the watch finds the files of a sandbox
// whose folder a symbolic link leads to, as a data directory of Dagu that is
// on another disk: the kernel names an open file by its path without links.
func TestUsageBehindLink(t *testing.T) {
	dir := t.TempDir()
	overlay, link := filepath.Join(dir, "overlay"), filepath.Join(dir, "link")
	require.NoError(t, os.Mkdir(overlay, 0o700))
	require.NoError(t, os.Symlink(overlay, link))
	// This process holds the files as runsc does.
	filestore, err := os.CreateTemp(overlay, filestorePrefix+"-*")
	require.NoError(t, err)
	defer func() { _ = filestore.Close() }()
	require.NoError(t, os.Remove(filestore.Name()))
	fd, err := unix.MemfdCreate("runsc-memory", unix.MFD_CLOEXEC)
	require.NoError(t, err)
	defer func() { _ = unix.Close(fd) }()

	memory, disk, err := openUsage(os.Getpid(), link)

	require.NoError(t, err)
	require.NoError(t, closeAll(memory, disk))
}

// TestAnswerFailure checks that a sandbox ends, with the reason, when the
// owner cannot answer a request of init, which would wait for the answer
// forever.
func TestAnswerFailure(t *testing.T) {
	s, fake := testSandbox(t)
	fake.request()
	// The owner has no descriptor left for the stream.
	free, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	require.NoError(t, err)
	require.NoError(t, unix.Close(free))
	var limit unix.Rlimit
	require.NoError(t, unix.Getrlimit(unix.RLIMIT_NOFILE, &limit))
	lowered := limit
	lowered.Cur = uint64(free)
	require.NoError(t, unix.Setrlimit(unix.RLIMIT_NOFILE, &lowered))
	_, err = s.Accept()
	require.NoError(t, unix.Setrlimit(unix.RLIMIT_NOFILE, &limit))
	require.ErrorIs(t, err, unix.EMFILE)

	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the sandbox went on after the owner failed to answer init")
	}
	assert.ErrorIs(t, s.Err(), unix.EMFILE)
}

// TestInitGone checks that a sandbox whose init ended before it took the
// stream that it asked for ends with the reason of init, and not with the
// answer that init could not take.
func TestInitGone(t *testing.T) {
	s, fake := testSandbox(t)
	fake.request()
	// Init ends: its socket closes, and then runsc ends.
	require.NoError(t, fake.conn.Close())
	_, err := s.Accept()
	require.ErrorIs(t, err, unix.EPIPE)
	require.NoError(t, fake.runscInput.Close())

	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the sandbox went on after init ended")
	}
	assert.ErrorContains(t, s.Err(), initEnded)
}

// initEnded is what the stand-in for runsc prints as it ends.
const initEnded = "sandbox init: ended"

// fakeInit plays init on its end of the socket on which it asks for
// streams.
type fakeInit struct {
	t    *testing.T
	conn *net.UnixConn
	// runscInput is the input of the stand-in for runsc, which ends once
	// it closes, as runsc does when init ends.
	runscInput *os.File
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

// testSandbox returns a sandbox with a stand-in for runsc, and init on the
// other end of its socket.
func testSandbox(t *testing.T) (*Sandbox, fakeInit) {
	t.Helper()
	host, guest, err := hostSocket()
	require.NoError(t, err)
	conn, err := net.FileConn(guest)
	_ = guest.Close()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	input, runscInput, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = runscInput.Close() })
	s := &Sandbox{
		cfg:    Config{Log: io.Discard},
		paths:  newPaths(t.TempDir()),
		host:   host,
		output: sandbox.NewTail(outputTail),
		done:   make(chan struct{}),
		runsc:  exec.Command("sh", "-c", "read -r line; echo "+initEnded+"; exit 1"),
	}
	s.runsc.Stdin, s.runsc.Stdout = input, s.output
	err = s.runsc.Start()
	_ = input.Close()
	require.NoError(t, err)
	go func() { s.end(s.runsc.Wait()) }()
	t.Cleanup(s.Kill)
	return s, fakeInit{t: t, conn: conn.(*net.UnixConn), runscInput: runscInput}
}
