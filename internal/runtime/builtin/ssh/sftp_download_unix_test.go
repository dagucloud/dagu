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
	assertOwnerPerm(t, filepath.Join(dest, "locked"), 0o500)
}

// A download that fails inside a read-only remote directory can be retried
// into the same destination, which ends as if the first download had not
// failed.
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
	assertOwnerPerm(t, filepath.Join(dest, "locked"), 0o500)
}

// A second download into the same destination writes into the read-only
// directory that the first one left, and the directory keeps its mode.
func TestDownloadDirAgain(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	remote := t.TempDir()
	locked := filepath.Join(remote, "locked")
	require.NoError(t, os.Mkdir(locked, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.Chmod(locked, 0o555))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	dest := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dest, "locked"), 0o755) })
	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	client := newTestSFTPClient(t)
	require.NoError(t, e.downloadDir(t.Context(), client, remote, dest))

	// The remote directory gains a file before the second download.
	require.NoError(t, os.Chmod(locked, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "b.txt"), []byte("b"), 0o644))
	require.NoError(t, os.Chmod(locked, 0o555))
	require.NoError(t, e.downloadDir(t.Context(), client, remote, dest))

	got, err := os.ReadFile(filepath.Join(dest, "locked", "b.txt"))
	require.NoError(t, err)
	assert.Equal(t, "b", string(got))
	assertOwnerPerm(t, filepath.Join(dest, "locked"), 0o500)
}

// A download into a symlink to a read-only directory does not make the
// directory writable: it fails, and the directory stays as it was.
func TestDownloadDirReadOnlySymlinkTarget(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	remote := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(remote, "locked"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(remote, "locked", "a.txt"), []byte("a"), 0o644))
	target := t.TempDir()
	require.NoError(t, os.Chmod(target, 0o555))
	t.Cleanup(func() { _ = os.Chmod(target, 0o755) })
	dest := t.TempDir()
	require.NoError(t, os.Symlink(target, filepath.Join(dest, "locked")))

	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	require.Error(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

	assert.NoFileExists(t, filepath.Join(target, "a.txt"))
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o555), info.Mode().Perm())
}

// A download never changes the mode of what it reaches through a symlink
// that leaves the destination. A read-only directory or file below the
// symlink's target makes the download fail and stays as it was, a writable
// file there is written but keeps its mode, and a new file starts with no
// more permissions than the remote mode.
func TestDownloadDirBelowSymlink(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	t.Run("Dir", func(t *testing.T) {
		t.Parallel()
		remote := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(remote, "link", "sub"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(remote, "link", "sub", "a.txt"), []byte("a"), 0o644))
		dest, target := symlinkDest(t)
		sub := filepath.Join(target, "sub")
		require.NoError(t, os.Mkdir(sub, 0o755))
		require.NoError(t, os.Chmod(sub, 0o555))
		t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })

		e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
		require.Error(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

		assert.NoFileExists(t, filepath.Join(sub, "a.txt"))
		info, err := os.Stat(sub)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o555), info.Mode().Perm())
	})

	t.Run("File", func(t *testing.T) {
		t.Parallel()
		remote := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(remote, "link"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(remote, "link", "a.txt"), []byte("new"), 0o644))
		dest, target := symlinkDest(t)
		file := filepath.Join(target, "a.txt")
		require.NoError(t, os.WriteFile(file, []byte("old"), 0o644))
		require.NoError(t, os.Chmod(file, 0o444))

		e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
		require.Error(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

		got, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, "old", string(got))
		info, err := os.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o444), info.Mode().Perm())
	})

	t.Run("WritableFile", func(t *testing.T) {
		t.Parallel()
		remote := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(remote, "link"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(remote, "link", "a.txt"), []byte("new"), 0o600))
		dest, target := symlinkDest(t)
		file := filepath.Join(target, "a.txt")
		require.NoError(t, os.WriteFile(file, []byte("old"), 0o644))
		require.NoError(t, os.Chmod(file, 0o644))

		e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
		require.NoError(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

		got, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, "new", string(got))
		info, err := os.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	})

	t.Run("NewFile", func(t *testing.T) {
		t.Parallel()
		remote := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(remote, "link"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(remote, "link", "a.txt"), []byte("new"), 0o600))
		dest, target := symlinkDest(t)

		e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
		require.NoError(t, e.downloadDir(t.Context(), newTestSFTPClient(t), remote, dest))

		info, err := os.Stat(filepath.Join(target, "a.txt"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})
}

// symlinkDest returns a destination whose entry "link" is a symlink to
// target, a directory outside the destination.
func symlinkDest(t *testing.T) (dest, target string) {
	t.Helper()
	dest, target = t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(target, filepath.Join(dest, "link")))
	return dest, target
}

// A download replaces a read-only local file that an earlier download left,
// and the file takes the remote mode again.
func TestDownloadFileReadOnlyLocalFile(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	remote := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(remote, []byte("new"), 0o644))
	require.NoError(t, os.Chmod(remote, 0o444))
	local := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(local, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(local, 0o444))

	e := &sftpExecutor{source: remote, destination: local, stdout: io.Discard, stderr: io.Discard}
	require.NoError(t, e.download(t.Context(), newTestSFTPClient(t)))

	got, err := os.ReadFile(local)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
	info, err := os.Stat(local)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o444), info.Mode().Perm())
}

// A failed replacement gives a read-only local file its mode back.
func TestDownloadFileFailureKeepsMode(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	// A remote directory opens as a file but fails to read, so the download
	// fails after the local file is made writable.
	remote := t.TempDir()
	local := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(local, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(local, 0o444))

	root, err := os.OpenRoot(filepath.Dir(local))
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	e := &sftpExecutor{stdout: io.Discard, stderr: io.Discard}
	require.Error(t, e.downloadFile(t.Context(), newTestSFTPClient(t), remote, local, root))

	info, err := os.Stat(local)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o444), info.Mode().Perm())
}

// A download into a symlink does not make its read-only target writable: it
// fails, and the target keeps its content and mode.
func TestDownloadFileReadOnlySymlinkTarget(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)

	remote := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(remote, []byte("new"), 0o644))
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(target, 0o444))
	local := filepath.Join(dir, "a.txt")
	require.NoError(t, os.Symlink(target, local))

	e := &sftpExecutor{source: remote, destination: local, stdout: io.Discard, stderr: io.Discard}
	require.Error(t, e.download(t.Context(), newTestSFTPClient(t)))

	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o444), info.Mode().Perm())
}

// assertOwnerPerm asserts the owner permissions of path. Its group and other
// permissions follow the umask.
func assertOwnerPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want, info.Mode().Perm()&0o700)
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
