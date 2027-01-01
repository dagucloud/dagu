// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"os"

	"golang.org/x/sys/windows"
)

var getConsoleMode = windows.GetConsoleMode
var setConsoleMode = windows.SetConsoleMode

// SupportsANSI reports whether f can display ANSI progress and enables it if needed.
func SupportsANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if getConsoleMode(h, &mode) != nil {
		return false
	}
	const flags = windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	return mode&flags == flags || setConsoleMode(h, mode|flags) == nil
}
