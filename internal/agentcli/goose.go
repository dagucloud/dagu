// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "github.com/dagucloud/dagu/v2/internal/ir"

// The provider goose runs the goose CLI.
func init() {
	define(CLI{
		Name: "goose",
		Harness: Invocation{
			Binary: "goose", PrefixArgs: []string{"run"}, FoldScript: true,
			Prompt:   Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--text"},
			Defaults: map[string]any{"quiet": true},
		},
		SkillAgent: &SkillAgent{ID: "goose", Root: ".goose"},
	})
}
