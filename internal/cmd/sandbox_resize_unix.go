// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package cmd

import (
	"os"
	"syscall"
)

// resizeSignals tell that the terminal changed its size.
var resizeSignals = []os.Signal{syscall.SIGWINCH}
