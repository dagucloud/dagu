// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "testing"

// harness.run passes the prompt to amp with -x and the script on stdin.
func TestAmpHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "amp", nil, "amp", []string{"-x", "hello"}, "context")
}
