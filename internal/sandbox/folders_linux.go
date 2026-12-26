// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"time"

	"golang.org/x/sys/unix"
)

const (
	// dirFlags opens a folder only to walk below it, which needs no right
	// to read it.
	dirFlags = unix.O_PATH
	// shareFlags opens a file or a folder for a bind mount.
	shareFlags = unix.O_PATH
)

// identify returns the identity of the open file fd, and whether it is a
// folder.
func identify(fd int) (id fileID, isDir bool, err error) {
	return statx(fd, "", unix.AT_EMPTY_PATH)
}

// identifyPath does what identify does for the file at path.
func identifyPath(path string) (id fileID, isDir bool, err error) {
	return statx(unix.AT_FDCWD, path, 0)
}

// statx identifies the file at path below dir, as the system call of that name
// takes them, with its time of birth if its file system keeps one. No program
// can change that time, unlike the other times of a file.
func statx(dir int, path string, flags int) (id fileID, isDir bool, err error) {
	var st unix.Statx_t
	if err := unix.Statx(dir, path, flags, unix.STATX_TYPE|unix.STATX_INO|unix.STATX_BTIME, &st); err != nil {
		return fileID{}, false, err
	}
	id = fileID{dev: unix.Mkdev(st.Dev_major, st.Dev_minor), ino: st.Ino}
	if st.Mask&unix.STATX_BTIME != 0 {
		id.born = time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).UnixNano()
	}
	return id, st.Mode&unix.S_IFMT == unix.S_IFDIR, nil
}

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
