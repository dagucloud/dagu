// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package output

import (
	"os"

	"golang.org/x/term"
)

// SupportsANSI reports whether f can display ANSI progress.
func SupportsANSI(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}
