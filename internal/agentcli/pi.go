// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider pi runs the pi coding agent.
func init() {
	define(CLI{
		Name:       "pi",
		Harness:    Invocation{Binary: "pi", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "pi"},
	})
}
