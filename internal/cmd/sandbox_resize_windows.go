// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmd

import "os"

// resizeSignals tell that the terminal changed its size, which Windows
// tells by no signal.
var resizeSignals []os.Signal
