// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmd

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// handleTagBits are the low bits of a handle value, which the kernel
// ignores: a value with one set names the handle below it.
const handleTagBits = 3

// openReportPipe returns the inherited pipe of handle, which the processes
// that the service starts do not inherit.
func openReportPipe(handle uintptr) (*os.File, error) {
	if handle&handleTagBits != 0 {
		return nil, errors.New("names no open pipe")
	}
	h := windows.Handle(handle)
	kind, err := windows.GetFileType(h)
	if err != nil {
		return nil, errors.New("names no open pipe: " + err.Error())
	}
	if kind != windows.FILE_TYPE_PIPE {
		return nil, errors.New("names no open pipe")
	}
	if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, err
	}
	return os.NewFile(handle, "report-pipe"), nil
}
