// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider aider runs Aider. The skills installer has no agent for
// it: its agent aider-desk is AiderDesk, not this CLI.
func init() {
	define(CLI{
		Name: "aider",
		Harness: Invocation{
			Binary: "aider", FoldScript: true,
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--message"},
		},
	})
}
