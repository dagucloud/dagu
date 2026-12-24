// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func TestMkdirAll(t *testing.T) {
	t.Run("MakesMissingFolders", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "a", "b")

		require.NoError(t, sandbox.MkdirAll(dir, 0o750))
		require.NoError(t, sandbox.MkdirAll(dir, 0o750))
		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
	t.Run("RefusesSymbolicLink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		err := sandbox.MkdirAll(filepath.Join(dir, "web", "node_modules"), 0o750)
		require.EqualError(t, err, filepath.Join(dir, "web")+" is a symbolic link, and a path of a sandboxed step cannot pass through one")
		entries, err := os.ReadDir(outside)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
	t.Run("RefusesFile", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), ".venv")
		require.NoError(t, os.WriteFile(file, nil, 0o600))

		require.ErrorContains(t, sandbox.MkdirAll(file, 0o750), "not a directory")
	})
}

func TestOpenFile(t *testing.T) {
	const flag = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	t.Run("OpensFile", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "build.log")

		file, err := sandbox.OpenFile(path, flag, 0o600)
		require.NoError(t, err)
		_, err = file.WriteString("ok")
		require.NoError(t, err)
		require.NoError(t, file.Close())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "ok", string(data))
	})
	// A program in a sandbox replaces a file that the host opens with a link
	// to another file of the host.
	t.Run("RefusesSymbolicLink", func(t *testing.T) {
		dir, host := t.TempDir(), filepath.Join(t.TempDir(), ".bashrc")
		require.NoError(t, os.WriteFile(host, []byte("host"), 0o600))
		path := filepath.Join(dir, "build.log")
		require.NoError(t, os.Symlink(host, path))

		_, err := sandbox.OpenFile(path, flag, 0o600)
		require.EqualError(t, err, path+" is a symbolic link, and a path of a sandboxed step cannot pass through one")
		data, err := os.ReadFile(host)
		require.NoError(t, err)
		assert.Equal(t, "host", string(data))
	})
	t.Run("RefusesSymbolicLinkAbove", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(outside, "id_ed25519"), []byte("key"), 0o600))
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "in")))

		_, err := sandbox.OpenFile(filepath.Join(dir, "in", "id_ed25519"), os.O_RDONLY, 0)
		require.EqualError(t, err, filepath.Join(dir, "in")+" is a symbolic link, and a path of a sandboxed step cannot pass through one")
	})
}

// A named pipe without a writer fails at once, as any other file that is not a
// regular file does.
func TestOpenRegularFileRefusesNamedPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output")
	require.NoError(t, unix.Mkfifo(path, 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := sandbox.OpenRegularFile(path)
		done <- err
	}()
	select {
	case err := <-done:
		require.EqualError(t, err, path+" is not a regular file")
	case <-time.After(10 * time.Second):
		t.Fatal("OpenRegularFile waits for a writer of the named pipe")
	}
}

func TestRemoveAll(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	tree := filepath.Join(dir, "output")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(tree, "sub", "link")))

	require.NoError(t, sandbox.RemoveAll(tree))
	_, err := os.Lstat(tree)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(outside, "keep"))
	require.NoError(t, err)
}
