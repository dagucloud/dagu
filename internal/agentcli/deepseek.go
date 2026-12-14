// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider deepseek runs the DeepSeek CLI, dsh, in its headless
// profile. The skills installer has no agent for it.
func init() {
	define(CLI{
		Name: "deepseek",
		Harness: Invocation{
			Binary: "dsh", PrefixArgs: []string{"--profile", "headless"}, FoldScript: true,
			// The prompt follows "--", so a prompt that starts with "-" is
			// never an option.
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--", Position: ir.HarnessPromptPositionAfterFlags},
		},
	})
}
