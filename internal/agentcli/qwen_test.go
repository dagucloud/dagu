// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"io"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An attempt on an anthropic-messages connection with every key that
// changes the command of qwen (Spec 091, "Command of qwen"). The auth type
// is that of the protocol, the tools that the step does not turn on are
// excluded, and a shell pattern is one rule. The prompt is the whole stdin.
func TestQwenCommand(t *testing.T) {
	t.Parallel()
	turns := 4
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
		SchemaFile: "/tmp/b/schema.json",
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
		"--json-schema", "@/tmp/b/schema.json",
	}, command.Args)
	stdin, err := io.ReadAll(command.Stdin)
	require.NoError(t, err)
	assert.Equal(t, "-review the diff", string(stdin))

	// qwen splits a rule at each comma, so such a pattern cannot pass.
	in.Tools.Builtin.Shell.Allow = []string{"echo a,b"}
	_, err = qwenCommand(in)
	require.ErrorContains(t, err, `"echo a,b"`)
}
