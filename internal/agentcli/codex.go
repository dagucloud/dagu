// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider codex runs the OpenAI Codex CLI.
func init() {
	define(CLI{
		Name: "codex",
		Harness: Invocation{
			Binary: "codex", PrefixArgs: []string{"exec"}, WorkDirOption: "cd",
			Prompt:   Prompt{Mode: ir.HarnessPromptModeArg},
			Defaults: map[string]any{"skip-git-repo-check": true},
		},
		SkillAgent: &SkillAgent{ID: "codex"},
	})
}
