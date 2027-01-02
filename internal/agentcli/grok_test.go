// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness.run passes grok the prompt with the script after it, since grok
// reads no stdin in headless mode.
func TestGrokHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "grok", map[string]any{"max_turns": 20},
		"grok", []string{"--single=hello\n\ncontext", "--max-turns", "20"}, "")
}

// The prompt is one argument with its option, so a prompt that starts with
// "-" is never an option.
func TestGrokAgentPrompt(t *testing.T) {
	t.Parallel()
	agent := Resolve("grok", nil).Agent()
	require.NotNil(t, agent)
	cmd, err := agent.Command(Input{Prompt: "--help"})
	require.NoError(t, err)
	assert.Equal(t, []string{"--single=--help"}, cmd.Args)
}
