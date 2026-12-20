// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package fileutil

import (
	"strings"
	"syscall"
)

// maxShortPath is the length from which a path takes the extended-length
// form: a directory must leave room for an 8.3 file name below MAX_PATH.
// The os package switches at the same length.
const maxShortPath = 248

// longPath returns path in the extended-length form when it is maxShortPath
// or more long, as the os package does for its own calls. A Windows API
// takes a longer path only in that form unless the system enables long
// paths. A shorter path, or one that cannot be resolved, is returned as is.
// So is a path already in that form, which Windows takes as written.
func longPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) {
		return path
	}
	full, err := syscall.FullPath(path)
	if err != nil || len(full) < maxShortPath {
		return path
	}
	switch {
	case strings.HasPrefix(full, `\\.\`):
		return full
	case strings.HasPrefix(full, `\\`):
		return `\\?\UNC\` + full[len(`\\`):]
	default:
		return `\\?\` + full
	}
}
