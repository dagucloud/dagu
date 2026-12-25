// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider cursor runs the Cursor CLI, cursor-agent.
func init() {
	define(CLI{
		Name: "cursor",
		Harness: Invocation{
			Binary: "cursor-agent", FoldScript: true, WorkDirOption: "workspace",
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"},
		},
		SkillAgent: &SkillAgent{ID: "cursor"},
		Sandbox: &Sandbox{
			Unattended: map[string]any{"force": true},
			Permission: Refusal{"force", "yolo", "autoreview"},
		},
	})
}
