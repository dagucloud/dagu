// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider cline runs the Cline CLI.
func init() {
	define(CLI{
		Name:       "cline",
		Harness:    clineHarness,
		SkillAgent: &SkillAgent{ID: "cline"},
	})
}

// clineHarness is how harness.run runs cline. The CLI reads its prompt from
// stdin, so a prompt of one word, which the CLI refuses as an argument, and a
// prompt that starts with "-" both reach it as written. It still needs a
// prompt argument to read stdin, and " " adds nothing to the prompt.
var clineHarness = Invocation{
	Binary:     "cline",
	PrefixArgs: []string{" "},
	Prompt:     Prompt{Mode: ir.HarnessPromptModeStdin},
}
