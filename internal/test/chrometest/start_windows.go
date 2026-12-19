// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package chrometest

import (
	"os/exec"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

// startBrowser starts cmd in a job object and returns a func that ends every
// process left in it. On Windows the processes a browser started can outlive
// it and keep its profile open.
func startBrowser(cmd *exec.Cmd) (func(), error) {
	proc, err := cmdutil.StartManagedProcess(cmd)
	if err != nil {
		return nil, err
	}
	return func() {
		_, _ = proc.Stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination()})
		_ = proc.Release()
	}, nil
}
