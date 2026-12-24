// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package sandbox

import (
	"os"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// No sandbox runs on this system, so no program of one puts a symbolic link
// on a path of the host, and the functions below do what those of os and
// fileutil do.

// OpenFile opens the file at path as os.OpenFile does.
func OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, perm) //nolint:gosec // a file of a step
}

// MkdirAll makes the folder at path and each folder above it that does not
// exist.
func MkdirAll(path string, perm os.FileMode) error {
	return fileutil.MkdirAll(path, perm)
}

// RemoveAll removes path and all it holds.
func RemoveAll(path string) error {
	return fileutil.RemoveAll(path)
}
