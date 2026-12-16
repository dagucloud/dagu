// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider amp runs Amp.
func init() {
	define(CLI{
		Name:       "amp",
		Harness:    Invocation{Binary: "amp", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-x"}},
		SkillAgent: &SkillAgent{ID: "amp"},
	})
}
