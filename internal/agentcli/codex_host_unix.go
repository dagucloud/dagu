// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package agentcli

import (
	"runtime"
	"slices"
)

// codexHostConfigs are the files of the host from which codex loads a
// configuration of the system, a managed configuration that ranks above its
// arguments, or requirements that can name a provider, a model catalog or a
// config server.
var codexHostConfigs = []string{
	"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml",
}

// codexHostConfig returns the first configuration file of the host that
// codex reads on this OS, whatever its CODEX_HOME, or "".
func codexHostConfig() (string, error) {
	paths := codexHostConfigs
	if runtime.GOOS == "darwin" {
		// A configuration profile delivers the managed preferences of the
		// domain com.openai.codex as these files.
		paths = append(slices.Clone(paths),
			"/Library/Managed Preferences/com.openai.codex.plist",
			"/Library/Managed Preferences/*/com.openai.codex.plist")
	}
	return firstHostConfig(paths)
}

// codexHostSkills returns the folder of the skills of the system that codex
// reads. The skills of the user are below HOME, which the attempt sets.
func codexHostSkills() string {
	return "/etc/codex/skills"
}
