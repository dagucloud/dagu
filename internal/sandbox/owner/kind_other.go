// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package owner

import "github.com/dagucloud/dagu/v2/internal/sandbox"

// errUnsupported is the error of each sandbox on this system.
var errUnsupported = &sandbox.HostError{Missing: []sandbox.Need{{
	What: "Sandboxes do not run on this operating system. They run on Linux, and on Macs with Apple silicon.",
	Fix:  "Run the sandboxed steps on Linux, or on a Mac with Apple silicon.",
}}, Unsupported: true}

func unsupported() error {
	return errUnsupported
}

func systemKind(string) (kind, error) {
	return nil, errUnsupported
}
