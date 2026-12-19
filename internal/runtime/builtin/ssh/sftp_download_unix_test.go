// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package ssh

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A remote directory without write permission still downloads with its files.
// A directory the download creates loses owner write permission once its
// entries are written, and the existing destination keeps its mode.
func TestDownloadDirReadOnlyRemoteDirectory(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	remote := filepath.Join(t.TempDir(), "src")
	locked := filepath.Join(remote, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "a.txt"), []byte("data"), 0o644))
	for _, dir := range []string{locked, remote} {
		require.NoError(t, os.Chmod(dir, 0o555))
	}
	t.Cleanup(func() {
		_ = os.Chmod(remote, 0o755)
		_ = os.Chmod(locked, 0o755)
	})

	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()
	server, err := sftp.NewServer(struct {
		io.Reader
		io.WriteCloser
	}{toServer, toClient})
	require.NoError(t, err)
	go func() { _ = server.Serve() }()
	client, err := sftp.NewClientPipe(fromServer, fromClient)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = toClient.Close()
		_ = client.Close()
	})

	dest := t.TempDir()
	require.NoError(t, os.Chmod(dest, 0o750))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dest, "locked"), 0o755) })
	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	require.NoError(t, e.downloadDir(t.Context(), client, remote, dest))

	got, err := os.ReadFile(filepath.Join(dest, "locked", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "data", string(got))
	info, err := os.Stat(dest)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), info.Mode().Perm())
	info, err = os.Stat(filepath.Join(dest, "locked"))
	require.NoError(t, err)
	// Group and other permissions follow the umask.
	assert.Equal(t, os.FileMode(0o500), info.Mode().Perm()&0o700)
}
