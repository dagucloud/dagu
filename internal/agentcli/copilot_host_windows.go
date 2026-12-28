// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package agentcli

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
	winreg "golang.org/x/sys/windows/registry"
)

// copilotPolicyKey is the registry key whose values are the managed
// settings that a device management system delivers to copilot.
const copilotPolicyKey = `SOFTWARE\Policies\GitHubCopilot`

// copilotHostConfig returns the first managed settings of the host that
// copilot reads on Windows, whatever its COPILOT_HOME, or "": the registry
// key of its policies, and the file managed-settings.json of the folder
// GitHubCopilot of Program Files.
func copilotHostConfig() (string, error) {
	key, err := winreg.OpenKey(winreg.LOCAL_MACHINE, copilotPolicyKey, winreg.QUERY_VALUE|winreg.WOW64_64KEY)
	switch {
	case err == nil:
		_ = key.Close()
		return `HKLM\` + copilotPolicyKey, nil
	case !errors.Is(err, winreg.ErrNotExist):
		return "", err
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		programFiles = `C:\Program Files`
	}
	return firstHostConfig([]string{filepath.Join(programFiles, "GitHubCopilot", "managed-settings.json")})
}
