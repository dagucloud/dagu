// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "golang.org/x/sys/unix"

const (
	// dirFlags opens a folder only to walk below it, which needs no right
	// to read it.
	dirFlags = unix.O_PATH
	// shareFlags opens a file or a folder for a bind mount.
	shareFlags = unix.O_PATH
)

func devOf(st *unix.Stat_t) uint64 { return st.Dev }

// pathOf returns path, the path of the open file fd that a walk took.
func pathOf(_ int, path string) (string, error) { return path, nil }

// isMountRoot tells whether path is a mount point, also of a bind mount of
// a folder of the same volume, which has the device of the folder above it.
// Before Linux 5.8, it does not know.
func isMountRoot(path string) bool {
	var st unix.Statx_t
	return unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &st) == nil &&
		st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}
