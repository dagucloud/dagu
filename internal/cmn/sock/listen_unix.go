// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package sock

import "os"

const socketFileMode = 0o600

// restrictToOwner lets only the account of the process connect to the socket
// at path.
func restrictToOwner(path string) error {
	return os.Chmod(path, socketFileMode)
}
