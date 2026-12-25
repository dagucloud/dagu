// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckSuperblock checks the superblock of a disk that init formatted
// for a sandbox of 256MiB, in testdata, and damaged copies of it.
func TestCheckSuperblock(t *testing.T) {
	whole, err := os.ReadFile("testdata/superblock.bin")
	require.NoError(t, err)
	require.Len(t, whole, superblockSize)
	const diskSize = 256 << 20
	damaged := func(at int, b byte) []byte {
		sb := slices.Clone(whole)
		sb[at] = b
		return sb
	}
	for _, tc := range []struct {
		name string
		sb   []byte
		size int64
		err  string
	}{
		{name: "whole", sb: whole, size: diskSize},
		{name: "on a grown disk", sb: whole, size: 2 * diskSize},
		{name: "zeros", sb: make([]byte, superblockSize), size: diskSize, err: "the disk holds no file system"},
		{name: "no checksums", sb: damaged(sbROCompat+1, whole[sbROCompat+1]&^(roCompatChecksum>>8)), size: diskSize, err: "the file system on the disk has no checksums"},
		// A reserved byte, which only the checksum reads.
		{name: "changed", sb: damaged(0x3f0, 0xa5), size: diskSize, err: "the superblock of the file system on the disk fails its checksum"},
		{name: "on a smaller disk", sb: whole, size: diskSize / 2, err: "the file system on the disk is larger than the disk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkSuperblock(tc.sb, tc.size)
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.err)
		})
	}
}
