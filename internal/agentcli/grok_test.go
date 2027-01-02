// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run passes grok the prompt with the script after it in one argument
// with its option, so a prompt that starts with "-" is never an option.
func TestGrokHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "grok", map[string]any{"max_turns": 20},
		"grok", []string{"--single=hello\n\ncontext", "--max-turns", "20"}, "")
}
