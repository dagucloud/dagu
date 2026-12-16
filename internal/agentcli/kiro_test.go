// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run runs kiro-cli chat without a terminal, with the prompt and
// the script after it as an argument, since kiro-cli reads no stdin beside
// a prompt argument.
func TestKiroHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "kiro", nil, "kiro-cli", []string{"chat", "--no-interactive", "hello\n\ncontext"}, "")
}
