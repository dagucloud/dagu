// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v3/internal/ir"

// The provider grok runs Grok Build.
func init() {
	define(CLI{
		Name: "grok",
		Harness: Invocation{
			Binary: "grok",
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg, escape: grokPrompt},
			// grok ignores its stdin in headless mode.
			FoldScript: true, WorkDirOption: "cwd",
		},
		SkillAgent: &SkillAgent{ID: "grok", Root: ".grok"},
		Sandbox: &Sandbox{
			// Without the option, a headless run ends at the first tool that
			// needs an approval. Rules of --deny hold beside it.
			Unattended: map[string]any{"always-approve": true},
			Permission: Refusal{"alwaysapprove", "yolo", "dangerouslyskippermissions", "permissionmode", "allow", "allowedtools"},
		},
	})
}

// grokPrompt returns the argument of the prompt. It joins the prompt to its
// option, since grok reads an argument that starts with "-" as an option.
func grokPrompt(prompt string) string {
	return "--single=" + prompt
}
