// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package owner

import (
	"fmt"
	"runtime"
)

// errUnsupported is the error of each sandbox on this system.
var errUnsupported = fmt.Errorf("sandboxes do not run on %s; they run on Linux and on macOS", runtime.GOOS)

func systemKind(string) (kind, error) {
	return nil, errUnsupported
}
