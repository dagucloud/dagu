// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// Oh My Pi reads the prompt from stdin in print mode, keeping options and
// file arguments out of the prompt even when it starts with "-" or "@".
func init() {
	define(CLI{
		Name: "omp",
		Harness: Invocation{
			Binary:        "omp",
			PrefixArgs:    []string{"-p"},
			Prompt:        Prompt{Mode: ir.HarnessPromptModeStdin},
			WorkDirOption: "cwd",
		},
	})
}
