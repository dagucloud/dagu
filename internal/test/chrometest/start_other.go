// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package chrometest

import "os/exec"

// startBrowser starts cmd. The processes a closed browser started end with
// it here, so the returned func has nothing to end.
func startBrowser(cmd *exec.Cmd) (func(), error) {
	return func() {}, cmd.Start()
}
