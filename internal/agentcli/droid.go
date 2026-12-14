// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider droid runs the Factory CLI, droid.
func init() {
	define(CLI{
		Name: "droid",
		Harness: Invocation{
			Binary: "droid", PrefixArgs: []string{"exec"}, FoldScript: true,
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
		},
		SkillAgent: &SkillAgent{ID: "droid"},
	})
}
