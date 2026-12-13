// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package harness

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	// codexPolicyKey is the key of the machine policy of codex, whose value
	// codexRequirementsValue names the requirements file in place of the
	// one in the system folder.
	codexPolicyKey         = `SOFTWARE\Policies\OpenAI\Codex`
	codexRequirementsValue = "RequirementsPath"
	// defaultProgramData is the folder that codex takes when the known
	// folder ProgramData does not resolve.
	defaultProgramData = `C:\ProgramData`
)

// codexHostConfigPatterns returns the configuration files and the skill
// folders of the host that codex reads on Windows, whatever its CODEX_HOME:
// config.toml and the skills of the system folder, the requirements file
// that the 64-bit machine policy names, or else requirements.toml in the
// system folder, and the skills of the user in the profile folder, which
// codex finds through the known folder and not through HOME. It resolves
// each as codex does. A policy that Dagu cannot read is an error.
func codexHostConfigPatterns() ([]string, error) {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || programData == "" {
		programData = defaultProgramData
	}
	dir := filepath.Join(programData, "OpenAI", "Codex")
	requirements := filepath.Join(dir, "requirements.toml")
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, codexPolicyKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
	switch {
	case err == nil:
		defer func() { _ = key.Close() }()
		path, _, err := key.GetStringValue(codexRequirementsValue)
		switch {
		case err == nil:
			requirements = path
		case !errors.Is(err, registry.ErrNotExist):
			return nil, err
		}
	case !errors.Is(err, registry.ErrNotExist):
		return nil, err
	}
	paths := []string{filepath.Join(dir, "config.toml"), requirements, filepath.Join(dir, "skills")}
	profile, err := windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
	if err != nil {
		return nil, err
	}
	return append(paths, filepath.Join(profile, ".agents", "skills")), nil
}
