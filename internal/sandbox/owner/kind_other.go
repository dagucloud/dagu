// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package owner

import (
	"fmt"
	"runtime"
)

func newKind() (kind, error) {
	return nil, fmt.Errorf("sandboxes do not run on %s yet; they run on Linux", runtime.GOOS)
}
