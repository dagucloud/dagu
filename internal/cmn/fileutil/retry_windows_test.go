// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package fileutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestIsTransientFileError_ClassifiesSharingViolationsOnly(t *testing.T) {
	t.Parallel()

	require.False(t, IsTransientFileError(windows.ERROR_ACCESS_DENIED))
	require.False(t, IsTransientFileError(os.ErrPermission))
	require.False(t, IsTransientFileError(errors.New("remove test: Access is denied.")))
	require.False(t, IsTransientFileError(&os.PathError{
		Op:   "open",
		Path: "sharing violation.txt",
		Err:  windows.ERROR_ACCESS_DENIED,
	}))

	require.True(t, IsTransientFileError(windows.ERROR_SHARING_VIOLATION))
	require.True(t, IsTransientFileError(windows.ERROR_LOCK_VIOLATION))
	require.True(t, IsTransientFileError(errors.New("The process cannot access the file because it is being used by another process.")))
	require.True(t, IsTransientFileError(errors.New("cannot access the file")))
	require.True(t, IsTransientFileError(errors.New("sharing violation")))
}

func TestRemove_ReadOnlyEntryClearsAttributeWithoutBackoff(t *testing.T) {
	t.Parallel()

	t.Run("Remove deletes read-only file at once", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "readonly.txt")
		require.NoError(t, os.WriteFile(path, []byte("locked"), 0o600))
		require.NoError(t, os.Chmod(path, 0o444))
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

		start := time.Now()
		require.NoError(t, Remove(path))
		require.Less(t, time.Since(start), 500*time.Millisecond)
		require.NoFileExists(t, path)
	})

	t.Run("RemoveAll deletes directory with read-only file at once", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "tree")
		require.NoError(t, os.MkdirAll(dir, 0o750))
		filePath := filepath.Join(dir, "readonly.txt")
		require.NoError(t, os.WriteFile(filePath, []byte("locked"), 0o600))
		require.NoError(t, os.Chmod(filePath, 0o444))
		t.Cleanup(func() { _ = os.Chmod(filePath, 0o600) })

		start := time.Now()
		require.NoError(t, RemoveAll(dir))
		require.Less(t, time.Since(start), 500*time.Millisecond)
		require.NoDirExists(t, dir)
	})

	t.Run("retryWindowsFileOp does not retry access denied", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		err := retryWindowsFileOp(func() error {
			attempts++
			return windows.ERROR_ACCESS_DENIED
		})
		require.ErrorIs(t, err, windows.ERROR_ACCESS_DENIED)
		require.Equal(t, 1, attempts)
	})

	t.Run("retryWindowsConcurrentOp retries concurrent access denied", func(t *testing.T) {
		t.Parallel()

		attempts := 0
		err := retryWindowsConcurrentOp(func() error {
			attempts++
			if attempts < 3 {
				return windows.ERROR_ACCESS_DENIED
			}
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, 3, attempts)
	})
}
