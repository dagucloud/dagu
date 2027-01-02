// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness.run passes agy the prompt with the script after it as -p, since
// agy reads no stdin beside a prompt argument.
func TestAntigravityHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "antigravity", map[string]any{"effort": "high"},
		"agy", []string{"-p", "hello\n\ncontext", "--effort", "high"}, "")
}

// agy 1.6.7 reads "--help" after -p as its option, and exits with 0 without
// running the prompt.
func TestAntigravityAgentPrompt(t *testing.T) {
	t.Parallel()
	agent := Resolve("antigravity", nil).Agent()
	require.NotNil(t, agent)
	cmd, err := agent.Command(Input{Prompt: "--help"})
	require.NoError(t, err)
	assert.Equal(t, []string{"-p", " --help"}, cmd.Args)
}
