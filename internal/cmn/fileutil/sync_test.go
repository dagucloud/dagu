// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"os"
	"path/filepath"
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

func TestMkdirAllDurableSyncsCreatedParents(t *testing.T) {
	base := t.TempDir()
	var synced []string
	OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, filepath.Clean(path))
		return nil
	})

	nested := filepath.Join(base, "2026", "12", "17", "run-1")
	require.NoError(t, MkdirAllDurable(nested+string(os.PathSeparator), 0o750))

	require.Equal(t, []string{
		filepath.Join(base, "2026", "12", "17"),
		filepath.Join(base, "2026", "12"),
		filepath.Join(base, "2026"),
		base,
	}, synced)

	// Calling again on an already-existing directory does not sync any parent.
	synced = nil
	require.NoError(t, MkdirAllDurable(nested, 0o750))
	require.Empty(t, synced)
}
