// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// OpenCode is the CLI of the provider opencode. harness.run can run it as
// the managed server of its execution host instead.
var OpenCode *CLI

func init() {
	OpenCode = define(CLI{
		Name: "opencode",
		Harness: Invocation{
			Binary: "opencode", PrefixArgs: []string{"run"}, WorkDirOption: "dir",
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
		},
		SkillAgent: &SkillAgent{ID: "opencode"},
	})
}
