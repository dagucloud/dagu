// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

// The provider antigravity runs the Antigravity CLI, agy.
func init() {
	define(CLI{
		Name: "antigravity",
		Harness: Invocation{
			Binary: "agy",
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p", escape: antigravityPrompt},
			// agy ignores its stdin when it has a prompt argument.
			FoldScript: true,
		},
		SkillAgent: &SkillAgent{ID: "antigravity-cli"},
		Sandbox: &Sandbox{
			// Without the option, agy -p denies each tool that needs an
			// approval. The option wins over --mode and the toolPermission
			// of --settings, and loosens --sandbox.
			Unattended: map[string]any{"dangerously-skip-permissions": true},
			Permission: Refusal{"dangerouslyskippermissions", "mode", "sandbox", "settings"},
		},
	})
}

// antigravityPrompt returns the argument of the prompt. agy reads one such as
// "--help" or "--mode=plan" as an option, so a prompt that starts with "-"
// gets one leading space, which agy passes to the model.
func antigravityPrompt(prompt string) string {
	if strings.HasPrefix(prompt, "-") {
		return " " + prompt
	}
	return prompt
}
