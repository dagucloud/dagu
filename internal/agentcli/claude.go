// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider claude runs Claude Code.
func init() {
	define(CLI{
		Name:       "claude",
		Harness:    Invocation{Binary: "claude", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "claude-code", Root: ".claude"},
	})
}
