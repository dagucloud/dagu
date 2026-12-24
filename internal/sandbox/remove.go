// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "os"

// RemoveAll removes path and what it holds, as os.RemoveAll does, also the
// folders that a sandbox keeps from changes by its programs while it runs.
func RemoveAll(path string) error {
	if err := unlockAll(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}
