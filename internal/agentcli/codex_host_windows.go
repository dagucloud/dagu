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

// codexRequirementsPolicyKey and codexRequirementsPolicyValue name the
// registry value from which codex reads the path of its requirements on
// Windows, in place of those of ProgramData.
const (
	codexRequirementsPolicyKey   = `SOFTWARE\Policies\OpenAI\Codex`
	codexRequirementsPolicyValue = "RequirementsPath"
)

// codexHostConfig returns the first configuration of the host that codex
// reads on Windows, whatever its CODEX_HOME, or "": the registry value that
// names its requirements, and the configuration, the requirements, the
// hooks and the command rules of the system in ProgramData. codex on Windows
// reads no managed configuration of CODEX_HOME.
func codexHostConfig() (string, error) {
	key, err := winreg.OpenKey(winreg.LOCAL_MACHINE, codexRequirementsPolicyKey, winreg.QUERY_VALUE|winreg.WOW64_64KEY)
	switch {
	case err == nil:
		_, _, err = key.GetStringValue(codexRequirementsPolicyValue)
		_ = key.Close()
		if !errors.Is(err, winreg.ErrNotExist) {
			return `HKLM\` + codexRequirementsPolicyKey + `\` + codexRequirementsPolicyValue, nil
		}
	case !errors.Is(err, winreg.ErrNotExist):
		return "", err
	}
	dir := codexSystemDir()
	return firstHostConfig([]string{
		filepath.Join(dir, "config.toml"), filepath.Join(dir, "requirements.toml"),
		filepath.Join(dir, "hooks.json"), filepath.Join(dir, "rules", "*.rules"),
	})
}

// codexHostSkills returns the folder of the skills of the system that codex
// reads.
func codexHostSkills() string {
	return filepath.Join(codexSystemDir(), "skills")
}

// codexSystemDir returns the folder of the files of the system of codex in
// ProgramData.
func codexSystemDir() string {
	// codex takes this folder when Windows cannot name ProgramData.
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		programData = `C:\ProgramData`
	}
	return filepath.Join(programData, "OpenAI", "Codex")
}
