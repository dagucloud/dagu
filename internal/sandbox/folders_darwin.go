// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// dirFlags opens a folder only to walk below it, which needs no right
	// to read it.
	dirFlags = unix.O_SEARCH
	// shareFlags opens a file or a folder to share it; a named pipe does
	// not block the open.
	shareFlags = unix.O_RDONLY | unix.O_NONBLOCK
)

// identify returns the identity of the open file fd, and whether it is a
// folder.
func identify(fd int) (id fileID, isDir bool, err error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fileID{}, false, err
	}
	id, isDir = idOf(&st)
	return id, isDir, nil
}

// identifyPath does what identify does for the file at path.
func identifyPath(path string) (id fileID, isDir bool, err error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return fileID{}, false, err
	}
	id, isDir = idOf(&st)
	return id, isDir, nil
}

// idOf leaves the time of birth out: a program can set it on macOS, and APFS
// gives no inode number twice.
func idOf(st *unix.Stat_t) (id fileID, isDir bool) {
	dev := uint64(uint32(st.Dev)) //nolint:gosec // dev_t names a device: the conversion keeps its 32 bits
	return fileID{dev: dev, ino: st.Ino}, st.Mode&unix.S_IFMT == unix.S_IFDIR
}

// pathOf returns the one path that the system gives the open file fd, which a
// walk reached by path: names in another case lead to the same folder, and
// so does a path below /System/Volumes/Data.
func pathOf(fd int, path string) (string, error) {
	var buf [unix.PathMax]byte
	_, _, errno := unix.Syscall(unix.SYS_FCNTL, uintptr(fd), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))) //nolint:gosec,staticcheck // F_GETPATH takes the address of its buffer, which no fcntl wrapper of x/sys/unix passes
	if errno != 0 {
		return "", &os.PathError{Op: "fcntl", Path: path, Err: errno}
	}
	return unix.ByteSliceToString(buf[:]), nil
}

// isMountRoot tells nothing here: a volume has its own device number, and
// macOS has no bind mounts.
func isMountRoot(string) bool { return false }
