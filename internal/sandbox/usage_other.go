// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !unix

package sandbox

import "io/fs"

// Allocated returns the size of the file of info: no sandbox runs on this
// system.
func Allocated(info fs.FileInfo) int64 {
	return info.Size()
}

func links(fs.FileInfo) uint64 { return 1 }

func sameDevice(fs.FileInfo, fs.FileInfo) bool { return true }
