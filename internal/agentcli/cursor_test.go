// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run passes cursor-agent the prompt with the script after it as
// -p, and asks for text output.
func TestCursorHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "cursor", nil, "cursor-agent", []string{"-p", "hello\n\ncontext", "--output-format", "text"}, "")
}
