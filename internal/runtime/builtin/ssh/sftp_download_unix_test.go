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
	skipAsRoot(t)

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

	dest := t.TempDir()
	require.NoError(t, os.Chmod(dest, 0o750))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dest, "locked"), 0o755) })
	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	require.NoError(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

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

// A download that fails inside a read-only remote directory leaves the local
// copy writable, so that a retry into the same destination finishes it.
func TestDownloadDirRetryAfterFailure(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	remote := t.TempDir()
	locked := filepath.Join(remote, "locked")
	file := filepath.Join(locked, "a.txt")
	require.NoError(t, os.Mkdir(locked, 0o755))
	// The unreadable file fails the first download after its directory is
	// created locally.
	require.NoError(t, os.WriteFile(file, []byte("data"), 0o000))
	require.NoError(t, os.Chmod(locked, 0o555))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	dest := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dest, "locked"), 0o755) })
	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	client := newTestSFTPClient(t)
	require.Error(t, e.downloadDir(t.Context(), client, remote, dest))

	require.NoError(t, os.Chmod(file, 0o644))
	require.NoError(t, e.downloadDir(t.Context(), client, remote, dest))
	got, err := os.ReadFile(filepath.Join(dest, "locked", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "data", string(got))
}

// skipAsRoot skips a test that relies on permission checks, which root
// bypasses.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses permission checks")
	}
}

// newTestSFTPClient returns a client of an SFTP server that runs in the test
// process and serves the local file system.
func newTestSFTPClient(t *testing.T) *sftp.Client {
	t.Helper()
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
	return client
}
