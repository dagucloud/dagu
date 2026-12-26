// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// No sandbox runs on this system, so no program of one puts a symbolic link
// in a folder of the host, and the functions below do what those of os and
// fileutil do.

// Share fails: no sandbox runs on this system.
func (Folders) Share(string) (*os.File, error) {
	return nil, errors.New("no sandbox runs on this system")
}

// InShared tells that the folder at path lies in no shared folder: no
// sandbox runs on this system.
func (Folders) InShared(string) (bool, error) { return false, nil }

// OpenFile opens the file at path as os.OpenFile does.
func (Folders) OpenFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag, perm) //nolint:gosec // a file of a step
}

// MkdirAll makes the folder at path and each folder above it that does not
// exist.
func (Folders) MkdirAll(path string, perm os.FileMode) error {
	return fileutil.MkdirAll(path, perm)
}

// MkdirAllIn makes the folder name of the folder dir, and each folder above
// it that does not exist.
func (Folders) MkdirAllIn(dir, name string, perm os.FileMode) error {
	return fileutil.MkdirAll(filepath.Join(dir, name), perm)
}

// Excluded fails: no sandbox runs on this system.
func (Folders) Excluded(context.Context, string, []string) ([]string, error) {
	return nil, errors.New("no sandbox runs on this system")
}

// Sweep does nothing: the list is empty on this system.
func (Folders) Sweep() (int, error) { return 0, nil }
