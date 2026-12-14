// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider qwen runs Qwen Code.
func init() {
	define(CLI{
		Name:       "qwen",
		Harness:    Invocation{Binary: "qwen", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "qwen-code", Root: ".qwen"},
	})
}
