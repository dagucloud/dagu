// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"io/fs"
	"os"
)

// copyOwner does nothing: a new file on Windows takes its access rules from
// the directory.
func copyOwner(fs.FileInfo, *os.File) error { return nil }
