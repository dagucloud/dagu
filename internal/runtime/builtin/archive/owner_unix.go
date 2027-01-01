// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package archive

import (
	"io/fs"
	"os"
	"syscall"
)

// copyOwner gives file the owner and group of the file info describes.
func copyOwner(info fs.FileInfo, file *os.File) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return file.Chown(int(stat.Uid), int(stat.Gid))
}
