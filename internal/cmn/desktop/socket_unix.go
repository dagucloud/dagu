// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package desktop

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

const socketFileMode = 0o600

// privateSocket gives the socket at path, which l listens on, mode 0600 and
// returns a listener that accepts only peers of the user's account.
func privateSocket(ctx context.Context, l net.Listener, path string) (net.Listener, error) {
	if err := os.Chmod(path, socketFileMode); err != nil {
		return nil, err
	}
	return &peerListener{Listener: l, ctx: ctx, uid: os.Geteuid()}, nil
}

// peerListener accepts the connections whose peer runs with the effective
// user ID uid, and closes the others before they are read.
type peerListener struct {
	net.Listener
	// ctx carries the logger of the warnings.
	ctx context.Context
	uid int
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := peerUID(conn)
		if err == nil && uid == l.uid {
			return conn, nil
		}
		_ = conn.Close()
		if err != nil {
			logger.Warn(l.ctx, "Closed a local socket connection whose peer account is unknown", tag.Error(err))
			continue
		}
		logger.Warn(l.ctx, "Closed a local socket connection from another account", slog.Int("uid", uid))
	}
}

// peerUID returns the effective user ID of the peer of conn, as the OS
// recorded it when the peer connected.
func peerUID(conn net.Conn) (int, error) {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return 0, fmt.Errorf("%T is not a socket", conn)
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid int
	var uidErr error
	if err := raw.Control(func(fd uintptr) {
		uid, uidErr = socketPeerUID(int(fd)) //nolint:gosec // a descriptor fits in int
	}); err != nil {
		return 0, err
	}
	return uid, uidErr
}
