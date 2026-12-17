// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package agentcli

import "runtime"

// copilotHostConfig returns the first managed settings of the host that
// copilot reads on this OS, whatever its COPILOT_HOME, or "".
func copilotHostConfig() (string, error) {
	if runtime.GOOS == "darwin" {
		// A configuration profile delivers the managed preferences of the
		// domain com.github.copilot as these files.
		return firstHostConfig([]string{
			"/Library/Application Support/GitHubCopilot/managed-settings.json",
			"/Library/Managed Preferences/com.github.copilot.plist",
			"/Library/Managed Preferences/*/com.github.copilot.plist",
		})
	}
	return firstHostConfig([]string{"/etc/github-copilot/managed-settings.json"})
}
