// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIsBlank checks how init tells a new disk from a formatted one: a disk
// of ext4 has its superblock at 1 KiB.
func TestIsBlank(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "disk")
	require.NoError(t, os.WriteFile(disk, make([]byte, 64<<10), 0o600))
	blank, err := isBlank(disk)
	require.NoError(t, err)
	assert.True(t, blank)

	f, err := os.OpenFile(disk, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteAt([]byte{0x53, 0xef}, 1024+0x38) // the magic number of ext4
	require.NoError(t, err)
	require.NoError(t, f.Close())
	blank, err = isBlank(disk)
	require.NoError(t, err)
	assert.False(t, blank)
}
