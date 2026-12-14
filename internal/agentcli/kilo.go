// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider kilo runs the Kilo Code CLI.
func init() {
	define(CLI{
		Name: "kilo",
		Harness: Invocation{
			Binary: "kilo", PrefixArgs: []string{"run"},
			Prompt:   Prompt{Mode: ir.HarnessPromptModeArg},
			Defaults: map[string]any{"auto": true},
		},
		SkillAgent: &SkillAgent{ID: "kilo"},
	})
}
