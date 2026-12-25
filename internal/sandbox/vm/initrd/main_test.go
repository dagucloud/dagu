// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// entry is an entry of a cpio archive in the "newc" format, as Linux reads
// it.
type entry struct {
	name     string
	mode     uint32
	uid, gid uint32
	mtime    uint32
	rdev     [2]uint32
	data     string
}

func TestWrite(t *testing.T) {
	var b bytes.Buffer
	write(&b, []byte("init program"), []byte("mke2fs!"))

	require.Equal(t, []entry{
		{name: "dev", mode: modeDir},
		{name: "dev/null", mode: modeNull, rdev: [2]uint32{1, 3}},
		{name: "init", mode: modeProgram, data: "init program"},
		{name: "mke2fs", mode: modeProgram, data: "mke2fs!"},
		{name: "TRAILER!!!"},
	}, readArchive(t, b.Bytes()))
}

// readArchive returns the entries of an archive, and fails the test unless
// it is well formed up to its last byte.
func readArchive(t *testing.T, archive []byte) []entry {
	t.Helper()
	var entries []entry
	for len(archive) > 0 {
		require.GreaterOrEqual(t, len(archive), 110, "a header is cut")
		require.Equal(t, "070701", string(archive[:6]))
		field := func(i int) uint32 {
			v, err := strconv.ParseUint(string(archive[6+8*i:14+8*i]), 16, 32)
			require.NoError(t, err)
			return uint32(v)
		}
		e := entry{mode: field(1), uid: field(2), gid: field(3), mtime: field(5), rdev: [2]uint32{field(9), field(10)}}
		size, nameSize := int(field(6)), int(field(11))
		nameEnd := 110 + nameSize
		require.Equal(t, byte(0), archive[nameEnd-1], "the name ends with NUL")
		e.name = string(archive[110 : nameEnd-1])
		dataStart := align(nameEnd)
		e.data = string(archive[dataStart : dataStart+size])
		entries = append(entries, e)
		archive = archive[align(dataStart+size):]
	}
	return entries
}

func align(n int) int { return (n + 3) &^ 3 }
