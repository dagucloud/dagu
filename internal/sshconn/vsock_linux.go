// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"fmt"
	"io"
	"net"

	"github.com/mdlayher/socket"
	"golang.org/x/sys/unix"
)

// vsockAddr is an AF_VSOCK address. Its String splits into host and port as
// a TCP address does, which known_hosts checking requires of a remote
// address.
type vsockAddr struct {
	cid, port uint32
}

func (vsockAddr) Network() string { return "vsock" }

func (a vsockAddr) String() string { return fmt.Sprintf("vsock/%d:%d", a.cid, a.port) }

// vsockConn is a connected AF_VSOCK stream socket. The net package cannot
// wrap one, so socket.Conn supplies I/O and deadlines through the runtime
// poller.
type vsockConn struct {
	*socket.Conn
	local, remote vsockAddr
}

func (c *vsockConn) LocalAddr() net.Addr  { return c.local }
func (c *vsockConn) RemoteAddr() net.Addr { return c.remote }

func dialVsock(ctx context.Context, cid, port uint32) (net.Conn, error) {
	remote := vsockAddr{cid: cid, port: port}
	if err := ctx.Err(); err != nil {
		return nil, &net.OpError{Op: "dial", Net: "vsock", Addr: remote, Err: err}
	}
	conn, err := socket.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0, "vsock", nil)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: "vsock", Addr: remote, Err: err}
	}
	if err := connectWithCancel(ctx, conn, func(ctx context.Context) error {
		_, err := conn.Connect(ctx, &unix.SockaddrVM{CID: cid, Port: port})
		return err
	}); err != nil {
		return nil, &net.OpError{Op: "dial", Net: "vsock", Addr: remote, Err: err}
	}
	var local vsockAddr
	if sa, err := conn.Getsockname(); err == nil {
		if vm, ok := sa.(*unix.SockaddrVM); ok {
			local = vsockAddr{cid: vm.CID, port: vm.Port}
		}
	}
	return &vsockConn{Conn: conn, local: local, remote: remote}, nil
}

// connectWithCancel runs connect while closing conn when ctx is canceled.
// mdlayher/socket v0.5.0 only watches ctx.Done() when ctx has no deadline, so
// closing conn ensures parent cancellation interrupts a pending connect before
// its timeout expires while preserving context.DeadlineExceeded on timeouts.
func connectWithCancel(ctx context.Context, conn io.Closer, connect func(context.Context) error) error {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	err := connect(ctx)
	if !stop() || err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	return nil
}
