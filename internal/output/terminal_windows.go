// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"os"

	"golang.org/x/sys/windows"
)

// SupportsANSI reports whether f can display ANSI progress and enables it if needed.
func SupportsANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return enableVT(h, mode, windows.SetConsoleMode)
}

func enableVT(h windows.Handle, mode uint32, setMode func(windows.Handle, uint32) error) bool {
	const flags = windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	return mode&flags == flags || setMode(h, mode|flags) == nil
}
