// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
)

// ListenUnix listens on a Unix socket named name in the folder dir, in
// place of a file that is there. The file stays when the listener closes,
// for the next listener to replace. The path of dir may be longer than the
// path of a socket can be.
func ListenUnix(dir, name string) (*net.UnixListener, error) {
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var l *net.UnixListener
	err := inDir(dir, name, func(path string) (err error) {
		l, err = net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
		return err
	})
	if err != nil {
		return nil, err
	}
	// The path that the listener knows may hold only within inDir.
	l.SetUnlinkOnClose(false)
	return l, nil
}

// DialUnix connects to the Unix socket named name in the folder dir, whose
// path may be longer than the path of a socket can be.
func DialUnix(dir, name string) (net.Conn, error) {
	var conn net.Conn
	err := inDir(dir, name, func(path string) (err error) {
		conn, err = net.Dial("unix", path)
		return err
	})
	return conn, err
}
