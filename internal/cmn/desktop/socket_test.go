// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The socket replaces a file that an earlier server left, serves a client
// of the user, and is removed when the listener closes.
func TestListenSocket(t *testing.T) {
	folder := openShortRuntimeFolder(t)
	id := testProfileID("a")
	path := folder.SocketPath(id)
	require.Equal(t, filepath.Join(folder.Path(), "aaaaaaaaaaaaaaaa.sock"), path)
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	listener, err := folder.ListenSocket(t.Context(), id)

	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	served := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_, err = conn.Write([]byte("ok"))
			_ = conn.Close()
		}
		served <- err
	}()
	conn, err := net.Dial("unix", path)
	require.NoError(t, err)
	reply, err := io.ReadAll(conn)
	_ = conn.Close()
	require.NoError(t, err)
	assert.Equal(t, "ok", string(reply))
	require.NoError(t, <-served)
	require.NoError(t, listener.Close())
	assert.NoFileExists(t, path)
}

// A client connects to the socket of a server of its own account.
func TestDialSocket(t *testing.T) {
	folder := openShortRuntimeFolder(t)
	id := testProfileID("a")
	listener, err := folder.ListenSocket(t.Context(), id)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		if conn, err := listener.Accept(); err == nil {
			_, _ = conn.Write([]byte("ok"))
			_ = conn.Close()
		}
	}()

	conn, err := DialSocket(t.Context(), folder.SocketPath(id))

	require.NoError(t, err)
	reply, err := io.ReadAll(conn)
	_ = conn.Close()
	require.NoError(t, err)
	assert.Equal(t, "ok", string(reply))
}

func TestListenSocketPathTooLong(t *testing.T) {
	folder := &RuntimeFolder{path: filepath.Join(t.TempDir(), strings.Repeat("d", socketPathLimit))}

	_, err := folder.ListenSocket(t.Context(), testProfileID("a"))

	require.ErrorContains(t, err, "is longer than the")
}

// openShortRuntimeFolder opens the runtime folder of a private Desktop
// folder whose path leaves room for a socket name, which the temporary
// folder of macOS is too deep for.
func openShortRuntimeFolder(t *testing.T) *RuntimeFolder {
	t.Helper()
	desktopFolder := filepath.Join(shortTempDir(t), "D")
	require.NoError(t, fileutil.MkdirPrivate(desktopFolder))
	useFolderAt(t, desktopFolder)
	folder, err := OpenRuntimeFolder()
	require.NoError(t, err)
	return folder
}

// shortTempDir returns a new folder with a short path, removed after the
// test.
func shortTempDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "dagu")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
