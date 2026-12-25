// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider kiro runs the Kiro CLI, kiro-cli.
func init() {
	define(CLI{
		Name: "kiro",
		Harness: Invocation{
			Binary: "kiro-cli", PrefixArgs: []string{"chat", "--no-interactive"},
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
			// kiro-cli reads no stdin when it has a prompt argument.
			FoldScript: true,
		},
		SkillAgent: &SkillAgent{ID: "kiro-cli", Root: ".kiro"},
		Sandbox: &Sandbox{
			Unattended: map[string]any{"trust-all-tools": true},
			Permission: Refusal{"trustalltools", "trusttools"},
		},
	})
}
