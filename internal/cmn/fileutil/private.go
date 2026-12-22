// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// privateDirMode is the mode of a directory only its owner may use.
const privateDirMode = 0o700

// restrictToOwner limits a directory to its owner. Tests replace it to fail.
var restrictToOwner = makePrivate

// MkdirPrivate creates dir and its missing parents, and makes dir usable by
// its owner only, also when it existed: mode 0700 on Unix, and on Windows an
// access list that grants only the current user, which files created in it
// inherit.
func MkdirPrivate(dir string) error {
	if err := MkdirAll(dir, privateDirMode); err != nil {
		return err
	}
	return RestrictToOwner(dir)
}

// EnsurePrivateDir creates a private child of a trusted directory. An
// existing directory is checked, never replaced or given new permissions.
func EnsurePrivateDir(ctx context.Context, dir string) error {
	if err := CheckPrivate(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var err error
	if runtime.GOOS == "windows" {
		err = publishPrivateDir(ctx, dir)
	} else if err = os.Mkdir(dir, privateDirMode); err == nil {
		// The umask can remove owner write access as well.
		if err := RestrictToOwner(dir); err != nil {
			return err
		}
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return CheckPrivate(dir)
}

// A crash before the Windows DACL is protected must not leave an inherited
// DACL at the final name. A competing creator may publish first.
func publishPrivateDir(ctx context.Context, dir string) error {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".private-*")
	if err != nil {
		return err
	}
	defer func() { _ = Remove(tmp) }()
	if err := RestrictToOwner(tmp); err != nil {
		return err
	}
	return RenameDirNoReplace(ctx, tmp, dir)
}

// RestrictToOwner makes the existing directory dir usable by its owner only,
// as MkdirPrivate does, and creates nothing. It fails with an error that
// wraps fs.ErrNotExist when dir is missing.
func RestrictToOwner(dir string) error {
	if err := restrictToOwner(dir); err != nil {
		// A path error keeps the path apart from the cause, so a caller
		// can report the cause alone.
		if _, ok := errors.AsType[*fs.PathError](err); ok {
			return err
		}
		return &fs.PathError{Op: "restrict to owner", Path: dir, Err: err}
	}
	return nil
}
