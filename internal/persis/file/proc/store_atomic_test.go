// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package proc_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis/file/proc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteProcFileAtomicRetriesMissingDirectoryRace(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "queue", "dag", "proc_test.proc")
	data := []byte("heartbeat")
	calls := 0

	err := proc.WriteProcFileAtomicWithCreateTempForTest(path, data, func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 1 {
			require.NoError(t, os.RemoveAll(dir))
		}
		return os.CreateTemp(dir, pattern)
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, calls, 2)

	got, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, got)
}

// macOS reports EINVAL rather than ENOENT when another process removes the
// directory while a file is being created in it, as happens when a run exits
// and prunes its empty proc directory while a new run acquires one there.
func TestWriteProcFileAtomicRetriesDirectoryRemovedDuringCreate(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "queue", "dag", "proc_test.proc")
	data := []byte("heartbeat")
	calls := 0

	err := proc.WriteProcFileAtomicWithCreateTempForTest(path, data, func(dir, pattern string) (*os.File, error) {
		calls++
		if calls == 1 {
			return nil, &os.PathError{Op: "open", Path: filepath.Join(dir, pattern), Err: syscall.EINVAL}
		}
		return os.CreateTemp(dir, pattern)
	})
	require.NoError(t, err)
	assert.Equal(t, 2, calls)

	got, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, got)
}

// Only the prune race is retried by the proc store itself. Any other create
// error is returned at once. The error is one fileutil does not treat as
// transient on any platform, so its own Windows retry does not run either.
func TestWriteProcFileAtomicDoesNotRetryOtherErrors(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "queue", "dag", "proc_test.proc")
	calls := 0
	createErr := &os.PathError{Op: "open", Path: path, Err: errors.New("disk full")}

	err := proc.WriteProcFileAtomicWithCreateTempForTest(path, []byte("heartbeat"), func(string, string) (*os.File, error) {
		calls++
		return nil, createErr
	})
	require.ErrorIs(t, err, createErr)
	assert.Equal(t, 1, calls)
}

func TestWriteProcFileAtomicWritesPrivateFileWithoutLeftovers(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "queue", "dag", "proc_test.proc")
	require.NoError(t, proc.WriteProcFileAtomicWithCreateTempForTest(path, []byte("one"), os.CreateTemp))
	require.NoError(t, proc.WriteProcFileAtomicWithCreateTempForTest(path, []byte("two"), os.CreateTemp))

	got, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, []byte("two"), got)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}
