// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// socketSuffix ends the name of the local socket of a profile in the
// runtime folder.
const socketSuffix = ".sock"

// SocketPath returns the path of the local socket of the profile id.
func (f *RuntimeFolder) SocketPath(id ProfileID) string {
	return filepath.Join(f.path, id.Key()+socketSuffix)
}

// SocketAccountError reports a local socket that a process of another account
// serves.
type SocketAccountError struct {
	// Path is the path of the socket.
	Path string
}

func (e *SocketAccountError) Error() string {
	return "The local socket " + e.Path + " belongs to another account"
}

// DialSocket connects to the local socket at path. On macOS and Linux it
// fails with *SocketAccountError, before anything is sent, when the server
// runs as another account. On Windows the access list of the runtime folder
// lets only the user create the socket.
func DialSocket(ctx context.Context, path string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := checkServerAccount(conn, path); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// ListenSocket listens on the local socket of the profile id, in place of a
// socket that an earlier server of the profile left. The caller holds the
// profile lock. Only the user can connect: on macOS and Linux the listener
// closes a connection from another account before it is read, and logs a
// warning to ctx.
func (f *RuntimeFolder) ListenSocket(ctx context.Context, id ProfileID) (net.Listener, error) {
	path := f.SocketPath(id)
	if err := checkSocketPath(path); err != nil {
		return nil, err
	}
	if err := fileutil.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	private, err := privateSocket(ctx, listener, path)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	return private, nil
}

// checkSocketPath fails when path is too long for the address of a Unix
// socket on this OS.
func checkSocketPath(path string) error {
	// The limit counts the NUL that ends the path in the socket address.
	if len(path) >= socketPathLimit {
		return fmt.Errorf("the socket path %s is longer than the %d bytes this OS allows", path, socketPathLimit-1)
	}
	return nil
}
