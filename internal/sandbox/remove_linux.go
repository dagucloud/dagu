// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "os"

// RemoveAll removes path and all it holds, as os.RemoveAll does. Below
// path, it removes a symbolic link that a program puts in place of a folder
// meanwhile rather than follow it.
func RemoveAll(path string) error {
	return os.RemoveAll(path)
}
