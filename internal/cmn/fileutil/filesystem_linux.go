// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// networkFileSystemTypes are the statfs types of network file systems.
var networkFileSystemTypes = map[uint32]bool{
	unix.AFS_FS_MAGIC:     true,
	unix.AFS_SUPER_MAGIC:  true,
	unix.CEPH_SUPER_MAGIC: true,
	unix.CIFS_SUPER_MAGIC: true,
	unix.CODA_SUPER_MAGIC: true,
	unix.NCP_SUPER_MAGIC:  true,
	unix.NFS_SUPER_MAGIC:  true,
	unix.SMB2_SUPER_MAGIC: true,
	unix.SMB_SUPER_MAGIC:  true,
	unix.V9FS_MAGIC:       true,
}

func onNetworkFileSystem(path string) (bool, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return false, &os.PathError{Op: "statfs", Path: path, Err: err}
	}
	// The type is a 32-bit magic number in a field whose width and sign
	// vary by architecture.
	return networkFileSystemTypes[uint32(stat.Type)], nil //nolint:gosec // See above.
}
