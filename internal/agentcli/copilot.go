// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider copilot runs the GitHub Copilot CLI.
func init() {
	define(CLI{
		Name:       "copilot",
		Harness:    Invocation{Binary: "copilot", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "github-copilot"},
	})
}
