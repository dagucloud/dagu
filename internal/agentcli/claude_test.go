// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The environment of the deployment can carry a model route of the egress
// proxy, a credential, and variables that pick the model, effort, or what the
// CLI loads. The step replaces or drops them (Spec 094, "Client settings";
// Spec 093, "Adapters") and keeps the operator's telemetry settings.
func TestClaudeEnvironment(t *testing.T) {
	t.Parallel()

	env := claudeEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=placeholder-of-the-proxy",
		"ANTHROPIC_AUTH_TOKEN=token",
		"CLAUDE_CODE_OAUTH_TOKEN=oauth",
		// Each of these gives the CLI a route that skips the relay.
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_USE_VERTEX=1",
		"ANTHROPIC_BEDROCK_BASE_URL=https://bedrock.example",
		"ANTHROPIC_VERTEX_PROJECT_ID=p",
		// Each of these picks a model, an effort, a request body, a
		// permission, or what the CLI loads or runs.
		"CLAUDE_CODE_SUBAGENT_MODEL=opus",
		"CLAUDE_CODE_EFFORT_LEVEL=max",
		"CLAUDE_CODE_EXTRA_BODY={}",
		"CLAUDE_CODE_PLUGIN_DIRS=/plugins",
		"CLAUDE_CODE_SIMPLE=1",
		"CLAUDE_CODE_SHELL_PREFIX=/wrap",
		"MAX_THINKING_TOKENS=32000",
		"CLAUDE_ENV_FILE=/env.sh",
		"CLAUDE_CONFIG_DIR=/home/user/.claude",
		// Telemetry stays the operator's choice.
		"CLAUDE_CODE_ENABLE_TELEMETRY=1",
		"CLAUDE_CODE_OTEL_FLUSH_TIMEOUT_MS=100",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318",
		// Windows reads a variable in any letter case.
		"Anthropic_Auth_Token=token",
		"Claude_Code_Simple=1",
		"NO_PROXY=10.0.0.0/8, example.org",
		"no_proxy=localhost",
		"No_Proxy=internal.example",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/attempt/config")

	got := map[string][]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		got[key] = append(got[key], value)
	}
	assert.Equal(t, []string{"http://127.0.0.1:4242"}, got["ANTHROPIC_BASE_URL"])
	assert.Equal(t, []string{"the-secret"}, got["ANTHROPIC_API_KEY"])
	assert.Empty(t, got["ANTHROPIC_AUTH_TOKEN"])
	assert.Empty(t, got["Anthropic_Auth_Token"])
	assert.Empty(t, got["CLAUDE_CODE_OAUTH_TOKEN"])
	for _, name := range []string{
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_VERTEX_PROJECT_ID",
		"CLAUDE_CODE_SUBAGENT_MODEL", "CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_EXTRA_BODY", "CLAUDE_CODE_PLUGIN_DIRS",
		"CLAUDE_CODE_SIMPLE", "Claude_Code_Simple", "CLAUDE_CODE_SHELL_PREFIX", "MAX_THINKING_TOKENS", "CLAUDE_ENV_FILE",
	} {
		assert.Empty(t, got[name], name)
	}
	assert.Equal(t, []string{"/attempt/config"}, got["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_ENABLE_TELEMETRY"])
	assert.Equal(t, []string{"100"}, got["CLAUDE_CODE_OTEL_FLUSH_TIMEOUT_MS"])
	assert.Equal(t, []string{"1"}, got["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"])
	assert.Equal(t, []string{"http://collector:4318"}, got["OTEL_EXPORTER_OTLP_ENDPOINT"])
	assert.Equal(t, []string{"/usr/bin"}, got["PATH"])
	assert.Equal(t, []string{"http://egress-proxy:3128"}, got["HTTPS_PROXY"], "the proxy for other traffic stays")
	assert.Equal(t, []string{"10.0.0.0/8,example.org,localhost,internal.example,127.0.0.1"}, got["NO_PROXY"])
	assert.Empty(t, got["No_Proxy"])
	assert.Equal(t, got["NO_PROXY"], got["no_proxy"])
}

// The builtin tools of a step become --tools, --allowedTools and
// --disallowedTools, right before the MCP flags (Spec 091, "Flags of the
// claude provider").
func TestClaudeArgsTools(t *testing.T) {
	t.Parallel()
	shell := &ir.BuiltinShell{Allow: []string{"git diff *", "go test"}, Deny: []string{"git push *"}}
	for _, tc := range []struct {
		name  string
		tools *ir.AgentCLIConfig
		want  []string
	}{
		{"none", nil, []string{"--tools", ""}},
		{"no builtin", &ir.AgentCLIConfig{}, []string{"--tools", ""}},
		{"read", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true}},
			[]string{"--tools", "Read", "--allowedTools", "Read"}},
		{"search", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Search: true}},
			[]string{"--tools", "Grep,Glob", "--allowedTools", "Grep", "Glob"}},
		{"shell", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Shell: &ir.BuiltinShell{Allow: []string{"ls"}}}},
			[]string{"--tools", "Bash", "--allowedTools", "Bash(ls)"}},
		{"all", &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Write: true, Edit: true, Search: true, Shell: shell}},
			[]string{
				"--tools", "Read,Write,Edit,Grep,Glob,Bash",
				"--allowedTools", "Read", "Write", "Edit", "Grep", "Glob", "Bash(git diff *)", "Bash(go test)",
				"--disallowedTools", "Bash(git push *)",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			command, err := claudeCommand(Input{Prompt: "Review.", System: "Be brief.", Tools: tc.tools, MCP: Delivery{Args: []string{"--strict-mcp-config", "--mcp-config", "/tmp/mcp.json"}}})
			require.NoError(t, err)
			args := command.Args
			start := slices.Index(args, "--append-system-prompt") + 2
			end := slices.Index(args, "--strict-mcp-config")
			assert.Equal(t, tc.want, args[start:end])
		})
	}
}

// The system text passes as written, its white space included.
func TestClaudeArgsSystem(t *testing.T) {
	t.Parallel()
	command, err := claudeCommand(Input{Prompt: "Review.", System: " Be brief.\n\n"})
	require.NoError(t, err)
	i := slices.Index(command.Args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, " Be brief.\n\n", command.Args[i+1])
}

// harness.run passes the prompt to claude with -p and the script on stdin.
func TestClaudeHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "claude", nil, "claude", []string{"-p", "hello"}, "context")
}
