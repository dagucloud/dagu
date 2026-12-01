// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Sync syncs a regular file and skips a pipe, which has nothing to persist
// and fails to sync. Test binaries skip syncs, so the test turns them on;
// it runs alone, before the parallel tests that read the switch.
func TestSyncRegularFilesOnly(t *testing.T) {
	skipSync = false
	t.Cleanup(func() { skipSync = true })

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
