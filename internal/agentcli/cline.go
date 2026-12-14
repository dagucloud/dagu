// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider cline runs the Cline CLI, which takes its prompt after its
// options.
func init() {
	define(CLI{
		Name: "cline",
		Harness: Invocation{
			Binary: "cline",
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg, Position: ir.HarnessPromptPositionAfterFlags},
		},
		SkillAgent: &SkillAgent{ID: "cline"},
	})
}
