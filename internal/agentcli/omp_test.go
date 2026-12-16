// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOMPHarnessRun(t *testing.T) {
	requireHarnessRun(t, "omp", map[string]any{"model": "openai/gpt-5.2", "no_session": true},
		"omp", []string{"-p", "--model", "openai/gpt-5.2", "--no-session"}, "hello\n\ncontext")
}

func TestOMPAgentPrompt(t *testing.T) {
	agent := Resolve("omp", nil).Agent()
	require.NotNil(t, agent)
	const prompt = "@notes.md\n--help"
	cmd, err := agent.Command(Input{Prompt: prompt})
	require.NoError(t, err)
	assert.Equal(t, []string{"-p"}, cmd.Args)
	assert.Equal(t, prompt, string(cmd.Stdin))
}
