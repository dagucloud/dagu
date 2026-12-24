// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package vm

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

// The superblock of ext4: its place on the disk, and its fields that tell
// whether it is whole.
const (
	superblockOffset = 1024
	superblockSize   = 1024

	sbBlocksLo     = 0x04
	sbLogBlockSize = 0x18
	sbMagic        = 0x38
	sbIncompat     = 0x60
	sbROCompat     = 0x64
	sbBlocksHi     = 0x150
	sbChecksumType = 0x175
	sbChecksum     = 0x3fc

	ext4Magic        = 0xef53
	incompat64Bit    = 0x80
	roCompatChecksum = 0x400
	checksumCRC32C   = 1
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// checkSuperblock returns why sb, the superblock of a disk of size bytes,
// is not that of a whole ext4 file system with checksums, as init formats
// one, or nil.
func checkSuperblock(sb []byte, size int64) error {
	if binary.LittleEndian.Uint16(sb[sbMagic:]) != ext4Magic {
		return errors.New("the disk holds no file system")
	}
	if binary.LittleEndian.Uint32(sb[sbROCompat:])&roCompatChecksum == 0 || sb[sbChecksumType] != checksumCRC32C {
		return errors.New("the file system on the disk has no checksums")
	}
	if ^crc32.Checksum(sb[:sbChecksum], castagnoli) != binary.LittleEndian.Uint32(sb[sbChecksum:]) {
		return errors.New("the superblock of the file system on the disk fails its checksum")
	}
	blocks := uint64(binary.LittleEndian.Uint32(sb[sbBlocksLo:]))
	if binary.LittleEndian.Uint32(sb[sbIncompat:])&incompat64Bit != 0 {
		blocks |= uint64(binary.LittleEndian.Uint32(sb[sbBlocksHi:])) << 32
	}
	if blocks<<(10+binary.LittleEndian.Uint32(sb[sbLogBlockSize:])) > uint64(size) { //nolint:gosec // a size is not negative
		return errors.New("the file system on the disk is larger than the disk")
	}
	return nil
}
