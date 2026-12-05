// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package desktop

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkPrivate fails unless dir is a folder, not a link to one, that the
// user owns and that group and others have no permission on.
func checkPrivate(dir string) error {
	return checkOwnedFolder(dir, 0o077)
}

// checkOnlyOwnerWrites fails unless dir is a folder, not a link to one, that
// the user owns and that group and others cannot write.
func checkOnlyOwnerWrites(dir string) error {
	return checkOwnedFolder(dir, 0o022)
}

func checkOwnedFolder(dir string, forbidden os.FileMode) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeDir {
		return fmt.Errorf("%s is not a folder", dir)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("%s belongs to another account", dir)
	}
	if mode := info.Mode().Perm(); mode&forbidden != 0 {
		return fmt.Errorf("%s has mode %v", dir, mode)
	}
	return nil
}
