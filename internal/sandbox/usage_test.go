// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DiskUsage counts the blocks of the files, as the disk of a VM is sparse,
// and leaves out a file with more than one link, as one that a sandbox
// shares by a hard link.
func TestDiskUsage(t *testing.T) {
	const mib = 1 << 20
	dir := t.TempDir()
	disk, err := os.Create(filepath.Join(dir, "disk.img"))
	require.NoError(t, err)
	require.NoError(t, disk.Truncate(1<<30))
	_, err = disk.WriteAt(make([]byte, mib), 0)
	require.NoError(t, err)
	require.NoError(t, disk.Close())
	require.NoError(t, os.Mkdir(filepath.Join(dir, "files"), 0o700))
	shared := filepath.Join(t.TempDir(), "shared")
	require.NoError(t, os.WriteFile(shared, make([]byte, 4*mib), 0o600))
	require.NoError(t, os.Link(shared, filepath.Join(dir, "files", "shared")))

	n, err := DiskUsage(dir)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(mib))
	assert.Less(t, n, int64(2*mib))
}
