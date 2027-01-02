// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"io/fs"
	"os"
)

// copyMode gives file the permission bits of the earlier archive that info
// describes. Tests replace it to fail.
var copyMode = func(info fs.FileInfo, file *os.File) error {
	return file.Chmod(info.Mode().Perm())
}
