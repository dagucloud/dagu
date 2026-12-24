// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// blankSize is how much of a disk is zeros until init formats it: a disk of
// ext4 has its superblock at 1 KiB.
const blankSize = 4 << 10

// prepareDisk makes the disk of a sandbox at path size bytes large: a new
// file, which stays sparse until init formats it, or the disk of an earlier
// start, which grows when size is larger, and which init then grows the
// file system of. It reports whether the disk holds a file system: the
// files of an earlier start. A disk with one does not shrink.
func prepareDisk(path string, size int64) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // in the folder of the sandbox
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	start := make([]byte, blankSize)
	if _, err := f.ReadAt(start, 0); err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read the disk of the sandbox: %w", err)
	}
	formatted := slices.ContainsFunc(start, func(b byte) bool { return b != 0 })
	switch {
	case formatted && info.Size() > size:
		return false, fmt.Errorf("the kept files of the sandbox, which stay for a later start, are on a disk of %s, and the disk of a sandbox on a Mac does not shrink to %s",
			sandbox.FormatSize(info.Size()), sandbox.FormatSize(size))
	case info.Size() != size:
		if err := f.Truncate(size); err != nil {
			return false, fmt.Errorf("give the disk of the sandbox %s: %w", sandbox.FormatSize(size), err)
		}
	}
	return formatted, nil
}
