// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package fileutil

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// A rename that a sharing violation delays checks again before it retries,
// so a check that fails meanwhile, as a lease that lapsed, stops the write:
// the destination keeps its contents and no staged file stays behind. Not
// parallel: it replaces the package's rename.
func TestWriteFileAtomicCheckedRetry(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "record.json")
	require.NoError(t, os.WriteFile(filePath, []byte("old"), 0o600))
	renames := 0
	original := replaceFileOp
	replaceFileOp = func(source, target string) error {
		renames++
		return &os.LinkError{Op: "rename", Old: source, New: target,
			Err: errors.New("the process cannot access the file because it is being used by another process")}
	}
	t.Cleanup(func() { replaceFileOp = original })

	checks := 0
	lapsed := errors.New("lease lapsed")
	err := WriteFileAtomicChecked(filePath, []byte("new"), 0o600, false, os.CreateTemp, func() error {
		checks++
		if checks > 1 {
			return lapsed
		}
		return nil
	})
	require.ErrorIs(t, err, lapsed)
	assert.Equal(t, 1, renames, "the retry did not rename")
	assert.Equal(t, 2, checks)
	data, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(data))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the staged file was removed")
}

// An exclusive write outlasts another process, such as a virus scanner, that
// briefly holds the staged file. The check, which runs before each attempt,
// opens the staged file before the first one and closes it before the second.
func TestWriteFileAtomicExclusiveRetry(t *testing.T) {
	t.Parallel()
	filePath := filepath.Join(t.TempDir(), "key")
	attempts := 0
	release := func() {}
	err := WriteFileAtomicChecked(filePath, []byte("new"), 0o600, true, os.CreateTemp, func() error {
		attempts++
		if attempts > 1 {
			release()
			return nil
		}
		staged, err := filepath.Glob(filePath + ".tmp.*")
		require.NoError(t, err)
		require.Len(t, staged, 1)
		name, err := windows.UTF16PtrFromString(staged[0])
		require.NoError(t, err)
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
			windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		require.NoError(t, err)
		release = sync.OnceFunc(func() { _ = windows.CloseHandle(handle) })
		t.Cleanup(release)
		return nil
	})
	require.NoError(t, err)
	assert.Greater(t, attempts, 1)
	data, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
}
