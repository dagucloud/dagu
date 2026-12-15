// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run runs kiro-cli chat without a terminal, with the prompt as an
// argument and the script on stdin.
func TestKiroHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "kiro", nil, "kiro-cli", []string{"chat", "--no-interactive", "hello"}, "context")
}
