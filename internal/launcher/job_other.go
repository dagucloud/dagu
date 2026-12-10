// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package launcher

import "os/exec"

// LaunchOutsideJobs reports true: job objects exist only on Windows, so no
// job holds the commands this process launches.
func LaunchOutsideJobs() (bool, error) {
	return true, nil
}

func launchOutsideJobs(*exec.Cmd) {}
