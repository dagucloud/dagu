// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package owner

import (
	"fmt"
	"runtime"
)

// errUnsupported is the error of each sandbox on this system.
var errUnsupported = fmt.Errorf("sandboxes do not run on %s yet; they run on Linux", runtime.GOOS)

func newKind() (kind, error) {
	return nil, errUnsupported
}
