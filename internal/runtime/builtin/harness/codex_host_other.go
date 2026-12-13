// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package harness

import (
	goruntime "runtime"
	"slices"
)

// codexHostConfigsUnix are the files of a Unix host from which codex loads
// a configuration of the system, a managed configuration that ranks above
// its arguments, or requirements that can name a provider, a model catalog
// or a config server, and the folder of the skills of the system.
var codexHostConfigsUnix = []string{
	"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml", "/etc/codex/skills",
}

// codexHostConfigPatterns returns the patterns of the configuration files
// and the skill folders of the host that codex reads on this OS, whatever
// its CODEX_HOME. The skills of the user are below HOME, which the attempt
// sets.
func codexHostConfigPatterns() ([]string, error) {
	if goruntime.GOOS != "darwin" {
		return codexHostConfigsUnix, nil
	}
	// A configuration profile delivers the managed preferences of the domain
	// com.openai.codex as these files.
	return append(slices.Clone(codexHostConfigsUnix),
		"/Library/Managed Preferences/com.openai.codex.plist",
		"/Library/Managed Preferences/*/com.openai.codex.plist"), nil
}
