// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On anthropic-messages, qwen takes the relay and the secret from the
// variables of the Anthropic route. The environment of the deployment can
// select another route, key or home in any letter case, and the step drops
// it.
func TestQwenEnvironment(t *testing.T) {
	t.Parallel()
	env := qwenEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"anthropic_api_key=user-key",
		"OPENAI_API_KEY=user-key",
		"Qwen_Home=/home/user/.qwen",
	}, Route{Protocol: connection.ProtocolAnthropicMessages, BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"QWEN_HOME=/tmp/home",
		"ANTHROPIC_BASE_URL=http://127.0.0.1:4242",
		"ANTHROPIC_API_KEY=the-secret",
	}, env)
}

// An attempt on an anthropic-messages connection with every key that
// changes the command of qwen (Spec 091, "Command of qwen"). The auth type
// is that of the protocol, the tools that the step does not turn on are
// excluded, and a shell pattern is one rule. The prompt is the whole stdin.
func TestQwenCommand(t *testing.T) {
	t.Parallel()
	turns := 4
	files := memFiles{}
	attempt := Attempt{Options: map[string]any{}}
	useQwenConnection(&attempt, Route{Protocol: connection.ProtocolAnthropicMessages, Model: "qwen3-coder"})
	in := Input{
		Attempt: attempt,
		Prompt:  "-review the diff",
		Model:   "qwen3-coder",
		System:  "Be brief.",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{
			Read:  true,
			Shell: &ir.BuiltinShell{Allow: []string{"git diff *"}, Deny: []string{"git diff --output *"}},
		}},
		MCP:        Delivery{Args: []string{"--mcp-config", "/tmp/a/mcp.json"}},
		MaxTurns:   &turns,
		SchemaJSON: `{"type":"object"}`,
		Files:      files,
	}
	command, err := qwenCommand(in)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"--output-format", "stream-json", "--auth-type", "anthropic", "--bare", "--chat-recording=false",
		"--model", "qwen3-coder",
		"--append-system-prompt", "Be brief.",
		"--exclude-tools", "edit", "notebook_edit", "get_goal", "update_goal", "run_shell_command(git diff --output *)",
		"--allowed-tools", "run_shell_command(git diff *)",
		"--mcp-config", "/tmp/a/mcp.json",
		"--max-session-turns", "4",
		"--json-schema", "@/read-only/schema.json",
	}, command.Args)
	assert.Equal(t, `{"type":"object"}`, string(files["schema.json"]))
	assert.Equal(t, "-review the diff", string(command.Stdin))

	// qwen splits a rule at each comma, so such a pattern cannot pass.
	in.Tools.Builtin.Shell.Allow = []string{"echo a,b"}
	_, err = qwenCommand(in)
	require.ErrorContains(t, err, `"echo a,b"`)
}

// harness.run passes the prompt to qwen with -p and the script on stdin.
func TestQwenHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "qwen", nil, "qwen", []string{"-p", "hello"}, "context")
}
