// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package sandbox

import "github.com/dagucloud/dagu/v2/internal/cmn/fileutil"

// RemoveAll removes path and all it holds. No sandbox runs on this system.
func RemoveAll(path string) error {
	return fileutil.RemoveAll(path)
}
