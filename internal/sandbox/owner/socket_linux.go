// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// dial connects to the owner of the sandbox in dir.
func dial(dir string) (net.Conn, error) {
	var conn net.Conn
	err := throughDir(dir, func(path string) (err error) {
		conn, err = net.Dial("unix", path)
		return err
	})
	return conn, err
}

// listen listens for the clients of the owner of the sandbox in dir, in
// place of a socket that an owner that ended left.
func listen(dir string) (net.Listener, error) {
	if err := os.Remove(filepath.Join(dir, socketFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var l *net.UnixListener
	err := throughDir(dir, func(path string) (err error) {
		l, err = net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
		return err
	})
	if err != nil {
		return nil, err
	}
	// The path through the descriptor ends with it; the socket file stays
	// for the next owner to replace.
	l.SetUnlinkOnClose(false)
	return l, nil
}

// throughDir calls f with the path of the socket in dir through a
// descriptor of dir, since the path of a socket has a short limit.
func throughDir(dir string, f func(path string) error) error {
	d, err := os.Open(dir) //nolint:gosec // the folder of a sandbox
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return f("/proc/self/fd/" + strconv.Itoa(int(d.Fd())) + "/" + socketFile)
}
