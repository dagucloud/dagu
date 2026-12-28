// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package agentcli

import (
	"path/filepath"

	"golang.org/x/sys/windows"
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
	if policy, err := hostPolicy(codexRequirementsPolicyKey, codexRequirementsPolicyValue); policy != "" || err != nil {
		return policy, err
	}
	dir := codexProgramDataDir()
	return firstHostConfig([]string{
		filepath.Join(dir, "config.toml"), filepath.Join(dir, "requirements.toml"),
		filepath.Join(dir, "hooks.json"), filepath.Join(dir, "rules", "*.rules"),
	})
}

// codexHostSkills returns the folder of the skills of the system that codex
// reads.
func codexHostSkills() string {
	return filepath.Join(codexProgramDataDir(), "skills")
}

// codexProgramDataDir returns the folder of the files of the system of codex
// in ProgramData.
func codexProgramDataDir() string {
	// codex takes this folder when Windows cannot name ProgramData.
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		programData = `C:\ProgramData`
	}
	return filepath.Join(programData, "OpenAI", "Codex")
}
