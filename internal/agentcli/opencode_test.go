// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// openCodeContent is the part of OPENCODE_CONFIG_CONTENT that the adapter
// writes.
type openCodeContent struct {
	Providers map[string]openCodeContentProvider `json:"providers"`
}

// openCodeContentProvider is a provider of OPENCODE_CONFIG_CONTENT.
type openCodeContentProvider struct {
	Package  string `json:"package"`
	Settings struct {
		BaseURL string `json:"baseURL"`
	} `json:"settings"`
	Models map[string]map[string]any `json:"models"`
}

func parseOpenCodeContent(t *testing.T, content string) openCodeContent {
	t.Helper()
	var parsed openCodeContent
	require.NoError(t, json.Unmarshal([]byte(content), &parsed), content)
	return parsed
}

// The provider dagu speaks the protocol that the connection serves for
// opencode through the provider package of that protocol, at the path that
// the relay serves its operations under. A model without an effort
// declares nothing, so opencode keeps its defaults, and a model with one
// lists it, since opencode applies only an effort that the model lists.
func TestOpenCodeConfig(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]struct{ pkg, baseURL string }{
		connection.ProtocolAnthropicMessages: {pkg: "@opencode/ai/providers/anthropic", baseURL: "http://127.0.0.1:4242/v1"},
		connection.ProtocolOpenAIChat:        {pkg: "@opencode/ai/providers/openai-compatible", baseURL: "http://127.0.0.1:4242"},
	}
	for protocol, want := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			dagu := openCodeProviderOf(t, openCodeConfig(Route{Protocol: protocol, BaseURL: "http://127.0.0.1:4242", Model: "claude-sonnet-4-6"}))
			assert.Equal(t, want.pkg, dagu.Package)
			assert.Equal(t, want.baseURL, dagu.Settings.BaseURL)
			assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {}}, dagu.Models)
		})
	}
	dagu := openCodeProviderOf(t, openCodeConfig(Route{
		Protocol: connection.ProtocolAnthropicMessages, BaseURL: "http://127.0.0.1:4242", Model: "claude-sonnet-4-6", Effort: "high",
	}))
	assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {"capabilities": map[string]any{
		"reasoning": map[string]any{"supported": true, "effort": []any{"high"}},
	}}}, dagu.Models)
}

// openCodeProviderOf returns the provider dagu of the config of env, the
// environment that openCodeConfig returns.
func openCodeProviderOf(t *testing.T, env []string) openCodeContentProvider {
	t.Helper()
	require.Len(t, env, 1)
	content, ok := strings.CutPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
	require.True(t, ok, env[0])
	return parseOpenCodeContent(t, content).Providers["dagu"]
}

// The environment of the deployment can hold a route, a credential, a
// config, a switch of opencode, and its homes in any letter case. The step
// drops them, and each home is a folder of the attempt.
func TestOpenCodeEnvironment(t *testing.T) {
	t.Parallel()
	env := openCodeEnvironment([]string{
		"PATH=/usr/bin",
		"OPENCODE_API_KEY=key",
		"OPENCODE_AUTH_CONTENT={}",
		"OPENCODE_CONFIG=/home/user/opencode.json",
		"opencode_config_dir=/home/user/.opencode",
		"OPENCODE_DISABLE_PROJECT_CONFIG=0",
		"OPENCODE_PERMISSION={}",
		"OPENCODE_DISABLE_CLAUDE_CODE=0",
		"Xdg_Config_Home=/home/user/.config",
		"XDG_DATA_HOME=/home/user/.local/share",
		"XDG_STATE_HOME=/home/user/.local/state",
		"xdg_cache_home=/home/user/.cache",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"XDG_CONFIG_HOME=" + filepath.Join("/tmp/home", "config"),
		"XDG_DATA_HOME=" + filepath.Join("/tmp/home", "data"),
		"XDG_STATE_HOME=" + filepath.Join("/tmp/home", "state"),
		"XDG_CACHE_HOME=" + filepath.Join("/tmp/home", "cache"),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// opencode replaces {env:...} and {file:...} in the text of its config. A
// model ID that a run sets, such as from a parameter, reaches the CLI as
// written, so it cannot read a variable or a file of the CLI into a
// request or the step's error.
func TestOpenCodeConfigModelID(t *testing.T) {
	t.Parallel()
	for _, model := range []string{"{env:HOME}", "{file:/etc/passwd}", "a}b{"} {
		env := openCodeConfig(Route{Protocol: connection.ProtocolAnthropicMessages, BaseURL: "http://127.0.0.1:4242", Model: model})
		content := strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
		assert.NotContains(t, content, model)
		assert.Equal(t, 1, strings.Count(content, "{env:"), "only the adapter's own apiKey is a reference")
		assert.Equal(t, map[string]map[string]any{model: {}}, parseOpenCodeContent(t, content).Providers["dagu"].Models)
	}
}

// An attempt of opencode on its model connection runs the agent dagu of the
// config of the attempt in the process of the CLI, with the prompt as its
// stdin, so a prompt that starts with "-" is no option. The first rule of
// the agent denies every action, and later ones allow the tools of the
// loopback MCP servers and the built-in tools of the step, with the deny
// patterns of shell after its allow patterns. A call of an MCP tool may
// last as long as the step, up to the longest delay of a JavaScript timer.
func TestOpenCodeCommand(t *testing.T) {
	t.Parallel()
	servers := []Server{
		{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", Tools: []string{"lookup"}, CallTimeout: 90*time.Second + 1},
		{Name: GatewayServer, URL: "http://127.0.0.1:2/mcp", Secret: "s2", Tools: []string{"docs__search"}},
	}
	delivery, err := openCodeDeliver(servers, memFiles{})
	require.NoError(t, err)
	assert.Equal(t, []string{"TOOL_BRIDGE_AUTH=s1", "MCP_GATEWAY_AUTH=s2"}, delivery.Env)

	attempt := Attempt{Options: map[string]any{}}
	useOpenCodeConnection(&attempt, Route{Model: "claude-sonnet-4-6", Effort: "high"})
	files := memFiles{}
	command, err := openCodeCommand(Input{
		Attempt: attempt, Files: files, Prompt: "-review the diff", System: "Be brief.",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Write: true, Edit: true,
			Shell: &ir.BuiltinShell{Allow: []string{"git diff *"}, Deny: []string{"git diff --output*"}}}},
		Servers: servers, MCP: delivery,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"run", "--format", "json", "--agent", "dagu", "--model", "dagu/claude-sonnet-4-6#high", "--standalone", "--title", "dagu",
	}, command.Args)
	assert.Equal(t, []string{"OPENCODE_CONFIG=/read-only/opencode.json"}, command.Env)
	assert.Equal(t, "-review the diff", string(command.Stdin))
	assert.JSONEq(t, `{
		"agents": {"dagu": {"mode": "primary", "permissions": [
			{"action": "*", "resource": "*", "effect": "deny"},
			{"action": "dagu_lookup", "resource": "*", "effect": "allow"},
			{"action": "dagu-gateway_docs__search", "resource": "*", "effect": "allow"},
			{"action": "read", "resource": "*", "effect": "allow"},
			{"action": "edit", "resource": "*", "effect": "allow"},
			{"action": "shell", "resource": "git diff *", "effect": "allow"},
			{"action": "shell", "resource": "git diff --output*", "effect": "deny"}
		]}},
		"mcp": {"servers": {
			"dagu": {"type": "remote", "url": "http://127.0.0.1:1/mcp", "headers": {"Authorization": "Bearer {env:TOOL_BRIDGE_AUTH}"},
				"oauth": false, "codemode": false, "protocol": "legacy", "timeout": {"execution": 90001}},
			"dagu-gateway": {"type": "remote", "url": "http://127.0.0.1:2/mcp", "headers": {"Authorization": "Bearer {env:MCP_GATEWAY_AUTH}"},
				"oauth": false, "codemode": false, "protocol": "legacy", "timeout": {"execution": 2147483647}}
		}},
		"instructions": ["/read-only/system.md"],
		"snapshots": false
	}`, string(files["opencode.json"]))
	assert.Equal(t, "Be brief.", string(files["system.md"]))
}

// harness.run runs opencode in the managed server of its host unless an
// option needs the CLI; managed: true makes such an option an error, and
// skills, which only the CLI takes, make it run the CLI.
func TestOpenCodeManaged(t *testing.T) {
	t.Parallel()
	managed := openCodeHarness.Managed

	mode, err := managed(map[string]any{"provider": "opencode", "model": "openai/gpt-5"})
	require.NoError(t, err)
	assert.Equal(t, ManagedMode{Managed: true}, mode)
	mode, err = mode.WithSkills()
	require.NoError(t, err)
	assert.Equal(t, ManagedMode{Reason: "declared skills require the local CLI"}, mode)

	mode, err = managed(map[string]any{"provider": "opencode", "share": true})
	require.NoError(t, err)
	assert.False(t, mode.Managed)
	assert.Contains(t, mode.Reason, "CLI integration")

	mode, err = managed(map[string]any{"provider": "opencode", "managed": true, "port": 4096})
	require.ErrorContains(t, err, `managed OpenCode does not support option "port"`)
	_, err = mode.WithSkills()
	require.ErrorContains(t, err, "skills do not support managed OpenCode")

	// Only the CLI takes arguments; an empty args gives it none.
	mode, err = managed(map[string]any{"provider": "opencode", "args": []string{}})
	require.NoError(t, err)
	assert.True(t, mode.Managed)
	_, err = managed(map[string]any{"provider": "opencode", "managed": true, "args": []string{"--share"}})
	require.ErrorContains(t, err, `managed OpenCode does not support option "args"`)
	// A loaded DAG holds args as a list of any, which the host reads to
	// decide whether to start the managed server.
	mode, err = managed(map[string]any{"provider": "opencode", "args": []any{"--share"}})
	require.NoError(t, err)
	assert.False(t, mode.Managed)
}

// harness.run runs opencode run with the prompt as an argument and the
// script on stdin.
func TestOpenCodeHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "opencode", nil, "opencode", []string{"run", "hello"}, "context")
}
