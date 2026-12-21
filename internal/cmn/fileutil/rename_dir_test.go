// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin || windows

package fileutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublishPrivateDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "grants")
	previous := restrictToOwner
	t.Cleanup(func() { restrictToOwner = previous })
	restrictToOwner = func(string) error { return os.ErrPermission }
	require.ErrorIs(t, publishPrivateDir(t.Context(), dir), os.ErrPermission)
	require.NoDirExists(t, dir)
	entries, err := ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)

	restrictToOwner = previous
	require.NoError(t, publishPrivateDir(t.Context(), dir))
	require.NoError(t, CheckPrivate(dir))
	require.Error(t, publishPrivateDir(t.Context(), dir))
	require.NoError(t, EnsurePrivateDir(t.Context(), dir))
}

func TestRenameDirNoReplace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	require.NoError(t, os.Mkdir(source, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("complete"), 0o600))
	require.NoError(t, os.Mkdir(target, 0o750))
	// POSIX rename would replace this empty directory.
	require.Error(t, RenameDirNoReplace(t.Context(), source, target))
	require.FileExists(t, filepath.Join(source, "SKILL.md"))
	require.NoFileExists(t, filepath.Join(target, "SKILL.md"))
	require.NoError(t, Remove(target))
	require.NoError(t, RenameDirNoReplace(t.Context(), source, target))
	require.FileExists(t, filepath.Join(target, "SKILL.md"))
	require.NoDirExists(t, source)
}
