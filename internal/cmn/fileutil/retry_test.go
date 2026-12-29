// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// RemoveInRoot deletes a file inside the root and refuses a name that
// leaves it, also through a symbolic link.
func TestRemoveInRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "inside.txt"), []byte("in"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "outside.txt"), []byte("out"), 0o600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	require.NoError(t, RemoveInRoot(root, "inside.txt"))
	require.NoFileExists(t, filepath.Join(dir, "inside.txt"))
	require.Error(t, RemoveInRoot(root, filepath.Join("..", filepath.Base(outside), "outside.txt")))
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link")))
		require.Error(t, RemoveInRoot(root, filepath.Join("link", "outside.txt")))
	}
	require.FileExists(t, filepath.Join(outside, "outside.txt"))
}

// RemoveAllInRoot deletes a tree inside the root and refuses a name that
// leaves it, also through a symbolic link.
func TestRemoveAllInRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tree", "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tree", "sub", "inside.txt"), []byte("in"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "tree"), 0o700))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	require.NoError(t, RemoveAllInRoot(root, "tree"))
	require.NoDirExists(t, filepath.Join(dir, "tree"))
	require.Error(t, RemoveAllInRoot(root, filepath.Join("..", filepath.Base(outside), "tree")))
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link")))
		require.Error(t, RemoveAllInRoot(root, filepath.Join("link", "tree")))
	}
	require.DirExists(t, filepath.Join(outside, "tree"))
}

// RenameInRoot replaces a file inside the root and refuses a name that
// leaves it, also through a symbolic link.
func TestRenameInRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "target.txt"), []byte("old"), 0o600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	require.NoError(t, RenameInRoot(root, "new.txt", "target.txt"))
	data, err := os.ReadFile(filepath.Join(dir, "target.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("new"), data)
	require.Error(t, RenameInRoot(root, "target.txt", filepath.Join("..", filepath.Base(outside), "target.txt")))
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link")))
		require.Error(t, RenameInRoot(root, "target.txt", filepath.Join("link", "target.txt")))
	}
	require.NoFileExists(t, filepath.Join(outside, "target.txt"))
}

// TestReplaceFile verifies replacing existing and missing target files.
func TestReplaceFile(t *testing.T) {
	t.Parallel()

	t.Run("overwrites existing target", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		source := filepath.Join(dir, "source.txt")
		target := filepath.Join(dir, "target.txt")
		require.NoError(t, os.WriteFile(source, []byte("new"), 0o600))
		require.NoError(t, os.WriteFile(target, []byte("old"), 0o600))

		require.NoError(t, ReplaceFile(source, target))

		data, err := os.ReadFile(target)
		require.NoError(t, err)
		require.Equal(t, []byte("new"), data)
		require.NoFileExists(t, source)
	})

	t.Run("creates missing target", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		source := filepath.Join(dir, "source.txt")
		target := filepath.Join(dir, "target.txt")
		require.NoError(t, os.WriteFile(source, []byte("new"), 0o600))

		require.NoError(t, ReplaceFile(source, target))

		data, err := os.ReadFile(target)
		require.NoError(t, err)
		require.Equal(t, []byte("new"), data)
		require.NoFileExists(t, source)
	})
}

func TestMkdirReadRenameAndRemove(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	nested := filepath.Join(dir, "nested", "directory")
	source := filepath.Join(dir, "source.txt")
	target := filepath.Join(dir, "target.txt")
	require.NoError(t, MkdirAll(nested, 0o750))
	require.DirExists(t, nested)
	require.NoError(t, os.WriteFile(source, []byte("data"), 0o600))

	entries, err := ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)

	info, err := Stat(source)
	require.NoError(t, err)
	require.Equal(t, int64(4), info.Size())

	data, err := ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, []byte("data"), data)

	require.NoError(t, Rename(source, target))
	require.NoFileExists(t, source)
	require.FileExists(t, target)

	require.NoError(t, Remove(target))
	require.NoFileExists(t, target)
}

// TestRemoveAll verifies recursive removal and symlink handling.
func TestRemoveAll(t *testing.T) {
	t.Parallel()

	t.Run("removes nested directory tree", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		nested := filepath.Join(target, "a", "b")
		require.NoError(t, os.MkdirAll(nested, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(target, "root.txt"), []byte("root"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(nested, "leaf.txt"), []byte("leaf"), 0o600))

		require.NoError(t, RemoveAll(target))

		require.NoDirExists(t, target)
	})

	t.Run("missing path is success", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, RemoveAll(filepath.Join(t.TempDir(), "missing")))
	})

	t.Run("removes symlink without following target", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		external := filepath.Join(dir, "external")
		require.NoError(t, os.MkdirAll(external, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(external, "keep.txt"), []byte("keep"), 0o600))

		target := filepath.Join(dir, "target")
		require.NoError(t, os.MkdirAll(target, 0o750))
		link := filepath.Join(target, "external-link")
		if err := os.Symlink(external, link); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("creating symlinks requires privilege on Windows: %v", err)
			}
			require.NoError(t, err)
		}

		require.NoError(t, RemoveAll(target))

		require.NoDirExists(t, target)
		require.FileExists(t, filepath.Join(external, "keep.txt"))
	})
}
