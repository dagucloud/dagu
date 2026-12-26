// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package platform

import (
	"fmt"
	"runtime"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// errUnsupported is the error of each sandbox on this system.
var errUnsupported = &sandbox.HostError{Missing: []sandbox.Need{{
	What: fmt.Sprintf("Sandboxes do not run on %s.", runtime.GOOS),
	Fix:  "Run the sandboxed steps on Linux, or on a Mac with Apple silicon.",
}}, Unsupported: true}

func unsupported() error {
	return errUnsupported
}

func systemKind(string) (Kind, error) {
	return nil, errUnsupported
}
