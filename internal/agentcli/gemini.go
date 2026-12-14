// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider gemini runs the Gemini CLI.
func init() {
	define(CLI{
		Name:       "gemini",
		Harness:    Invocation{Binary: "gemini", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "gemini-cli"},
	})
}
