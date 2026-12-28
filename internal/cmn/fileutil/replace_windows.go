// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package fileutil

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func replaceFile(source, target string) error {
	return moveFile(source, target, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func installFileNoReplace(source, target string) error {
	return moveFile(source, target, windows.MOVEFILE_WRITE_THROUGH)
}

func moveFile(source, target string, flags uint32) error {
	sourcePath, err := windows.UTF16PtrFromString(longPath(source))
	if err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	targetPath, err := windows.UTF16PtrFromString(longPath(target))
	if err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}

	if err := windows.MoveFileEx(sourcePath, targetPath, flags); err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	return nil
}

func syncDir(string) error {
	// MoveFileEx with MOVEFILE_WRITE_THROUGH provides the durable rename
	// behavior available through the Windows API.
	return nil
}

// clearReadOnlyDir clears the read-only attribute of the directory at path
// and reports whether it did. os.Remove clears it on a file but not on a
// directory, which then fails to delete with "Access is denied", an error
// that is retried as a sharing violation would be.
func clearReadOnlyDir(path string) bool {
	p, err := syscall.UTF16PtrFromString(longPath(path))
	if err != nil {
		return false
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil || attrs&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&syscall.FILE_ATTRIBUTE_READONLY == 0 {
		return false
	}
	return syscall.SetFileAttributes(p, attrs&^syscall.FILE_ATTRIBUTE_READONLY) == nil
}
