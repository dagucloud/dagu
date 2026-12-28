// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// vsockConn is a stream of vsock. Package net makes no connection of vsock,
// so the stream is a file in non-blocking mode, which the poller serves.
type vsockConn struct {
	*os.File
	local, remote vsockAddr
}

// vsockAddr is an address of vsock.
type vsockAddr struct {
	cid, port uint32
}

func (vsockAddr) Network() string { return "vsock" }

func (a vsockAddr) String() string {
	return strconv.FormatUint(uint64(a.cid), 10) + ":" + strconv.FormatUint(uint64(a.port), 10)
}

// dialVsock opens a stream to a port of the host.
func dialVsock(port uint32) (net.Conn, error) {
	fd, err := connectVsock(port)
	if err != nil {
		return nil, err
	}
	local, err := unix.Getsockname(fd)
	if err == nil {
		err = unix.SetNonblock(fd, true)
	}
	if err != nil {
		closeFD(fd)
		return nil, fmt.Errorf("vsock port %d of the host: %w", port, err)
	}
	l, ok := local.(*unix.SockaddrVM)
	if !ok {
		closeFD(fd)
		return nil, fmt.Errorf("vsock port %d of the host: the socket has an address of %T", port, local)
	}
	return &vsockConn{
		File:   os.NewFile(uintptr(fd), "vsock:"+strconv.FormatUint(uint64(port), 10)),
		local:  vsockAddr{cid: l.CID, port: l.Port},
		remote: vsockAddr{cid: unix.VMADDR_CID_HOST, port: port},
	}, nil
}

// connectVsock returns a socket in blocking mode with a stream to a port of
// the host. A signal, as at the end of each command, interrupts a connect
// that waits, and the kernel then gives the attempt up, so that the next
// one takes a new socket.
func connectVsock(port uint32) (int, error) {
	for {
		fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return -1, fmt.Errorf("vsock port %d of the host: %w", port, err)
		}
		err = unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: port})
		if err == nil {
			return fd, nil
		}
		closeFD(fd)
		if !errors.Is(err, unix.EINTR) {
			return -1, fmt.Errorf("vsock port %d of the host: %w", port, err)
		}
	}
}

func (c *vsockConn) LocalAddr() net.Addr  { return c.local }
func (c *vsockConn) RemoteAddr() net.Addr { return c.remote }

// CloseWrite ends the bytes that the stream sends, and keeps it open for
// reading.
func (c *vsockConn) CloseWrite() error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var shutdownErr error
	if err := raw.Control(func(fd uintptr) {
		shutdownErr = unix.Shutdown(int(fd), unix.SHUT_WR) //nolint:gosec // a descriptor fits in an int.
	}); err != nil {
		return err
	}
	return shutdownErr
}
