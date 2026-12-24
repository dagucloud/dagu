// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// The functions below work on files of the host that a sandboxed step uses.
// A program in a sandbox can put a symbolic link in a shared folder, and the
// host must not follow one to another of its files (Spec 117, "Files").

// OpenFile opens the file at path, an absolute path, as os.OpenFile does,
// but fails at a symbolic link anywhere on the path.
func OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	dir, err := walk(filepath.Dir(path), false, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	name := filepath.Base(path)
	fd, err := unix.Openat(dir, name, flag|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return nil, walkError(dir, name, path, err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// MkdirAll makes the folder at path, an absolute path, and each folder above
// it that does not exist, as os.MkdirAll does, but fails at a symbolic link
// anywhere on the path.
func MkdirAll(path string, perm os.FileMode) error {
	fd, err := walk(path, true, perm)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// RemoveAll removes path and all it holds, as os.RemoveAll does. Below
// path, it removes a symbolic link that a program puts in place of a folder
// meanwhile rather than follow it.
func RemoveAll(path string) error {
	return os.RemoveAll(path)
}

// walk opens the folder at path one folder at a time from the root folder,
// and fails at one that is a symbolic link. With mkdir set, it makes each
// folder that does not exist with perm.
func walk(path string, mkdir bool, perm os.FileMode) (int, error) {
	if !filepath.IsAbs(path) {
		return -1, fmt.Errorf("%s is not an absolute path", path)
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: "/", Err: err}
	}
	walked := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(filepath.Clean(path), "/"), "/") {
		if name == "" {
			continue
		}
		walked = filepath.Join(walked, name)
		next, err := openDir(fd, name)
		if mkdir && errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(fd, name, uint32(perm.Perm())); err == nil || errors.Is(err, unix.EEXIST) {
				next, err = openDir(fd, name)
			}
		}
		if err != nil {
			err = walkError(fd, name, walked, err)
			_ = unix.Close(fd)
			return -1, err
		}
		_ = unix.Close(fd)
		fd = next
	}
	return fd, nil
}

// openDir opens the folder name in dir to walk below it, but not a symbolic
// link to one.
func openDir(dir int, name string) (int, error) {
	return unix.Openat(dir, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// walkError returns the error of the open of name in dir, whose path is
// path. It tells a symbolic link, which O_NOFOLLOW refuses, from a file that
// is not a folder.
func walkError(dir int, name, path string, err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		var st unix.Stat_t
		if unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("%s is a symbolic link, and a path of a sandboxed step cannot pass through one", path)
		}
	}
	return &os.PathError{Op: "open", Path: path, Err: err}
}
