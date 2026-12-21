// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// Sync syncs a regular file and skips a pipe, which has nothing to persist
// and fails to sync, and files opened for synchronous writes get O_SYNC.
// Test binaries skip syncs, so the test turns them on; it runs alone, before
// the parallel tests that read the switch.
func TestSyncRegularFilesOnly(t *testing.T) {
	skipSync = false
	t.Cleanup(func() { skipSync = true })

	require.Equal(t, os.O_SYNC, SyncWritesFlag())

	f, err := os.Create(filepath.Join(t.TempDir(), "data"))
	require.NoError(t, err)
	_, err = f.WriteString("data")
	require.NoError(t, err)
	require.NoError(t, Sync(f))
	require.NoError(t, f.Close())
	require.Error(t, Sync(f), "a closed file reaches the sync")

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	require.NoError(t, Sync(writer))
}

// MkdirAllDurable syncs the entry of each directory it creates before it
// creates anything inside it, so that a directory holding another is always
// durable. It also syncs the entry of the deepest directory that existed,
// which another call may have created without syncing.
func TestMkdirAllDurable(t *testing.T) {
	t.Run("SyncsEachEntryBeforeGoingDeeper", func(t *testing.T) {
		base := t.TempDir()
		synced := recordDirSyncs(t, nil)

		dir := filepath.Join(base, "a", "b", "c")
		require.NoError(t, MkdirAllDurable(dir+string(os.PathSeparator), 0o750))

		require.DirExists(t, dir)
		require.Equal(t, []string{
			filepath.Dir(base),
			base,
			filepath.Join(base, "a"),
			filepath.Join(base, "a", "b"),
		}, *synced)
	})

	t.Run("DoesNotRelyOnConcurrentCreator", func(t *testing.T) {
		// Another call creates a while this one syncs the entry of base.
		base := t.TempDir()
		a := filepath.Join(base, "a")
		synced := recordDirSyncs(t, func(path string) error {
			if path == filepath.Dir(base) {
				return os.Mkdir(a, 0o750)
			}
			return nil
		})

		require.NoError(t, MkdirAllDurable(filepath.Join(a, "b"), 0o750))

		require.Equal(t, []string{filepath.Dir(base), base, a}, *synced)
	})

	t.Run("PermissionDenied", func(t *testing.T) {
		// The directory above the deepest existing one may be someone else's
		// and unreadable. A directory that receives a new entry may not be.
		base := t.TempDir()
		deny := func(dir string) func(string) error {
			return func(path string) error {
				if path == dir {
					return &os.PathError{Op: "open", Path: path, Err: syscall.EACCES}
				}
				return nil
			}
		}

		recordDirSyncs(t, deny(filepath.Dir(base)))
		require.NoError(t, MkdirAllDurable(filepath.Join(base, "a"), 0o750))

		recordDirSyncs(t, deny(base))
		require.ErrorIs(t, MkdirAllDurable(filepath.Join(base, "b"), 0o750), os.ErrPermission)
	})
}

// recordDirSyncs makes SyncDir record each directory it is given and return
// what fn returns for it, or nil when fn is nil.
func recordDirSyncs(t *testing.T, fn func(path string) error) *[]string {
	t.Helper()
	var synced []string
	OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		if fn == nil {
			return nil
		}
		return fn(path)
	})
	return &synced
}
