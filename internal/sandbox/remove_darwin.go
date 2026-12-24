// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// unlockAll clears the immutable flag of each folder at or below path,
// which a sandbox VM sets on the folders through which it shares files.
func unlockAll(path string) error {
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return err
		}
		if st.Flags&unix.UF_IMMUTABLE == 0 {
			return nil
		}
		return unix.Chflags(p, int(st.Flags&^unix.UF_IMMUTABLE))
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
