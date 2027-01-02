// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run passes agy the prompt with the script after it as -p, since
// agy reads no stdin beside a prompt argument.
func TestAntigravityHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "antigravity", map[string]any{"effort": "high"},
		"agy", []string{"-p", "hello\n\ncontext", "--effort", "high"}, "")
}
