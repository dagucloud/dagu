// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// DiskUsage returns the bytes that the files in the folder dir take on its
// disk: the blocks that each has, since the disk of a VM is a sparse file.
// It counts a file with more than one link not at all, as a file of the
// host that a sandbox shares by a hard link, and does not enter another
// file system, as the mounts of a running sandbox.
func DiskUsage(dir string) (int64, error) {
	root, err := os.Lstat(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since the walk read its folder.
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() && path != dir && !sameDevice(root, info) {
			return filepath.SkipDir
		}
		if info.Mode().IsRegular() && links(info) == 1 {
			total += Allocated(info)
		}
		return nil
	})
	return total, err
}
