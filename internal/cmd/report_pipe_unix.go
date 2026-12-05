// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package cmd

import (
	"errors"
	"os"
	"syscall"
)

// openReportPipe returns the inherited pipe of file descriptor fd, which the
// processes that the service starts do not inherit.
func openReportPipe(fd uintptr) (*os.File, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(fd), &stat); err != nil {
		return nil, errors.New("names no open pipe: " + err.Error())
	}
	if uint32(stat.Mode)&syscall.S_IFMT != syscall.S_IFIFO {
		return nil, errors.New("names no open pipe")
	}
	syscall.CloseOnExec(int(fd))
	return os.NewFile(fd, "report-pipe"), nil
}
