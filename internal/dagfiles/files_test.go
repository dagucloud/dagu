// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagfiles_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each change names the file it read by its hash, so no save or deletion
// lands on a file that changed since.
func TestWriteChecksHash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	created, err := dagfiles.Write(dir, "scripts/load.sh", []byte("one"), "")
	require.NoError(t, err)
	assert.True(t, created)
	_, err = dagfiles.Write(dir, "scripts/load.sh", []byte("two"), "")
	require.ErrorIs(t, err, dagfiles.ErrConflict)

	created, err = dagfiles.Write(dir, "scripts/load.sh", []byte("two"), sha("one"))
	require.NoError(t, err)
	assert.False(t, created)
	_, err = dagfiles.Write(dir, "scripts/load.sh", []byte("three"), sha("one"))
	require.ErrorIs(t, err, dagfiles.ErrConflict)
	require.ErrorIs(t, dagfiles.Remove(dir, "scripts/load.sh", sha("one")), dagfiles.ErrConflict)
	require.ErrorIs(t, dagfiles.Remove(dir, "scripts/load.sh", ""), dagfiles.ErrConflict)
	assert.Equal(t, "two", read(t, dir, "scripts/load.sh"))

	require.NoError(t, dagfiles.Remove(dir, "scripts/load.sh", sha("two")))
	require.ErrorIs(t, dagfiles.Remove(dir, "scripts/load.sh", sha("two")), os.ErrNotExist)
	// A hash names a file that was read, so a save does not bring back one
	// that was deleted since.
	_, err = dagfiles.Write(dir, "scripts/load.sh", []byte("three"), sha("two"))
	require.ErrorIs(t, err, dagfiles.ErrConflict)
	_, err = dagfiles.Write(dir, "gone/load.sh", []byte("three"), sha("two"))
	require.ErrorIs(t, err, dagfiles.ErrConflict)
	assert.NoDirExists(t, filepath.Join(dir, "gone"), "a refused save made a folder")

	entries, err := os.ReadDir(filepath.Join(dir, "scripts"))
	require.NoError(t, err)
	assert.Empty(t, entries, "a temporary file is left")
}

// A crash keeps a new file and the folders made for it: the folder of each
// new entry is synced, and no other.
func TestWriteSyncsNewFolders(t *testing.T) {
	dir := t.TempDir()
	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})

	_, err := dagfiles.Write(dir, "a/b/load.sh", nil, "")
	require.NoError(t, err)
	assert.Equal(t, []string{dir, filepath.Join(dir, "a"), filepath.Join(dir, "a", "b")}, synced)

	synced = nil
	_, err = dagfiles.Write(dir, "a/b/load.sh", []byte("x"), sha(""))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "a", "b")}, synced)
}

func TestWriteMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no executable bit")
	}
	dir := t.TempDir()

	// An empty script gets its shebang later.
	_, err := dagfiles.Write(dir, "run.sh", nil, "")
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), mode(t, dir, "run.sh"))
	_, err = dagfiles.Write(dir, "run.sh", []byte("#!/bin/sh\n"), sha(""))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), mode(t, dir, "run.sh"))

	// Any other file keeps its mode.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "data.csv"), []byte("a"), 0o640))
	require.NoError(t, os.Chmod(filepath.Join(dir, "data.csv"), 0o640))
	_, err = dagfiles.Write(dir, "data.csv", []byte("b"), sha("a"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), mode(t, dir, "data.csv"))
	_, err = dagfiles.Write(dir, "data.csv", []byte("#!/usr/bin/env python3\n"), sha("b"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), mode(t, dir, "data.csv"))
}

func TestReadContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, "small.txt", "hello")
	write(t, dir, "large.txt", "hello world")
	write(t, dir, "binary.bin", "a\x00b")
	write(t, dir, "empty.txt", "")

	file, err := dagfiles.Read(dir, "small.txt", 5)
	require.NoError(t, err)
	assert.Equal(t, dagfiles.File{Content: []byte("hello"), Hash: sha("hello"), Size: 5}, file)
	file, err = dagfiles.Read(dir, "empty.txt", 5)
	require.NoError(t, err)
	assert.Equal(t, dagfiles.File{Content: []byte{}, Hash: sha(""), Size: 0}, file)

	for rel, content := range map[string]string{"large.txt": "hello world", "binary.bin": "a\x00b"} {
		file, err := dagfiles.Read(dir, rel, 5)
		require.NoError(t, err)
		assert.Equal(t, dagfiles.File{Hash: sha(content), Size: int64(len(content))}, file, rel)
	}
}

func TestPathsStayInside(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside")
	write(t, outside, "secret.sh", "secret")
	// The DAG directory itself may be a link, as on Kubernetes.
	target := filepath.Join(parent, "target")
	write(t, target, "load.sh", "ok")
	dir := filepath.Join(parent, "dags")
	symlink(t, target, dir)
	symlink(t, outside, filepath.Join(target, "scripts"))
	symlink(t, filepath.Join(outside, "secret.sh"), filepath.Join(target, "link.sh"))

	file, err := dagfiles.Read(dir, "load.sh", 1<<20)
	require.NoError(t, err)
	assert.Equal(t, "ok", string(file.Content))

	invalid := []string{"../outside/secret.sh", "/etc/passwd", "a/../load.sh", ""}
	if runtime.GOOS == "windows" {
		// A backslash separates folders there, which the rules never see.
		invalid = append(invalid, `scripts\.env`)
	}
	for _, rel := range invalid {
		_, err := dagfiles.Read(dir, rel, 1<<20)
		require.ErrorIs(t, err, dagfiles.ErrInvalidPath, rel)
	}
	for _, rel := range []string{"scripts/secret.sh", "link.sh"} {
		_, err := dagfiles.Read(dir, rel, 1<<20)
		require.ErrorIs(t, err, dagfiles.ErrLink, rel)
		_, err = dagfiles.Write(dir, rel, []byte("changed"), sha("secret"))
		require.ErrorIs(t, err, dagfiles.ErrLink, rel)
		require.ErrorIs(t, dagfiles.Remove(dir, rel, sha("secret")), dagfiles.ErrLink, rel)
	}
	_, err = dagfiles.ReadDir(dir, "scripts")
	require.ErrorIs(t, err, dagfiles.ErrLink)
	assert.Equal(t, "secret", read(t, outside, "secret.sh"))
}

// A path names what exists only as spelled on disk and through no link, so
// that one file has one path.
func TestCheckExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, "scripts/load.sh", "ok")
	symlink(t, filepath.Join(dir, "scripts", "load.sh"), filepath.Join(dir, "link.sh"))

	require.NoError(t, dagfiles.CheckExisting(dir, "scripts/load.sh"))
	require.NoError(t, dagfiles.CheckExisting(dir, "scripts/new/load.sh"))
	require.ErrorIs(t, dagfiles.CheckExisting(dir, "link.sh"), dagfiles.ErrLink)
	require.ErrorIs(t, dagfiles.CheckExisting(dir, "scripts/load.sh/x"), dagfiles.ErrNotDir)
	require.ErrorIs(t, dagfiles.CheckExisting(dir, "../x"), dagfiles.ErrInvalidPath)

	if !fileutil.IsCaseInsensitiveFS(filepath.Join(dir, "scripts", "load.sh")) {
		return
	}
	err := dagfiles.CheckExisting(dir, "Scripts/LOAD.sh")
	require.ErrorIs(t, err, dagfiles.ErrSpelling)
	assert.Contains(t, err.Error(), "scripts/load.sh")
	require.ErrorIs(t, dagfiles.CheckExisting(dir, "SCRIPTS/new.sh"), dagfiles.ErrSpelling)
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func read(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(data)
}

func mode(t *testing.T, dir, rel string) os.FileMode {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return info.Mode().Perm()
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
}
