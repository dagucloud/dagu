// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The custom model of an attempt speaks the protocol of the connection
// through the provider type of droid for it, at the relay's root, where
// droid adds the paths of the operations. droid expands variables in the
// key only, so a model ID that a run sets reaches the CLI as written. The
// effort level is a level of the model, so that droid applies it.
func TestDroidModels(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]string{
		connection.ProtocolAnthropicMessages: "anthropic",
		connection.ProtocolOpenAIResponses:   "openai",
		connection.ProtocolOpenAIChat:        "generic-chat-completion-api",
	}
	for protocol, provider := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			config := droidConfig(Route{Protocol: protocol, BaseURL: "http://127.0.0.1:4242", Model: "${HOME}", Effort: "xhigh"})

			var settings struct {
				CustomModels []map[string]any `json:"customModels"`
			}
			require.NoError(t, json.Unmarshal(config[".factory/settings.json"], &settings))
			assert.Equal(t, []map[string]any{{
				"id": "custom:${HOME}", "model": "${HOME}", "provider": provider, "baseUrl": "http://127.0.0.1:4242",
				"apiKey": "${MODEL_RELAY_API_KEY}", "reasoningEffort": "xhigh",
			}}, settings.CustomModels)
		})
	}
}

// The environment of the deployment can name another login, route, or
// settings of droid in a variable of Factory or of droid, in any letter
// case. The step drops them, the config directory of the attempt is the
// home of droid, and only an unroutable address can take the request of
// the feature flags of Factory.
func TestDroidEnvironment(t *testing.T) {
	t.Parallel()
	env := droidEnvironment([]string{
		"PATH=/usr/bin",
		"FACTORY_API_KEY=fk-user",
		"factory_runtime_settings_path=/home/user/settings.json",
		"Droid_Whole_Process_Sandbox_Private_Settings_Dir=/home/user",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/config")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"FACTORY_HOME_OVERRIDE=/tmp/config",
		"FACTORY_DISABLE_KEYRING=1",
		"FACTORY_API_BASE_URL=http://127.0.0.1:0",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// An attempt of droid on its model connection runs the prompt of stdin with
// the custom model, the effort level, folder trust, and no telemetry or
// session sync, the system text as a file, and only the built-in tools of
// the step and the servers with a tool.
func TestDroidCommand(t *testing.T) {
	t.Parallel()
	attempt := Attempt{Options: map[string]any{}}
	useDroidConnection(&attempt, Route{Model: "claude-sonnet-4-6", Effort: "high"})
	servers := []Server{
		{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Tools: []string{"lookup"}},
		{Name: GatewayServer, URL: "http://127.0.0.1:2/mcp"},
	}

	files := memFiles{}
	command, err := droidCommand(Input{
		Attempt: attempt, Files: files, Prompt: "-review the diff", System: "Be brief.",
		Tools:   &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Search: true}},
		Servers: servers,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"exec", "--output-format", "stream-json", "--disable-builtin-skills", "--auto", "high",
		"--model", "custom:claude-sonnet-4-6", "--no-cloud-sync", "--no-telemetry", "--reasoning-effort", "high",
		"--require-folder-trust",
		"--only-tools", "ToolSearch,Read,Grep,Glob,LS,MCP:dagu",
		"--append-system-prompt-file", "/read-only/system.md",
	}, command.Args)
	assert.Equal(t, "Be brief.", string(files["system.md"]))
	assert.Equal(t, "-review the diff", string(command.Stdin))
}

// The mcp.json of an attempt in the home of droid names each server with
// its secret in a variable. A call may last as long as the step, up to the
// longest time limit of droid.
func TestDroidDeliver(t *testing.T) {
	t.Parallel()
	for timeout, want := range map[time.Duration]int64{
		0:                       math.MaxInt32,
		90*time.Second + 1:      90001,
		1000 * 24 * time.Hour:   math.MaxInt32,
		1500 * time.Microsecond: 2,
	} {
		files := memFiles{}
		delivery, err := droidDeliver([]Server{
			{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", CallTimeout: timeout},
			{Name: GatewayServer, URL: "http://127.0.0.1:2/mcp", Secret: "s2", CallTimeout: timeout},
		}, files)
		require.NoError(t, err)
		assert.Equal(t, []string{"TOOL_BRIDGE_AUTH=s1", "MCP_GATEWAY_AUTH=s2"}, delivery.Env)

		var config struct {
			MCPServers map[string]droidMCPServer `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal(files[".factory/mcp.json"], &config))
		assert.Equal(t, map[string]droidMCPServer{
			BridgeServer: {
				Type: "http", URL: "http://127.0.0.1:1/mcp", Timeout: want,
				Headers: map[string]string{"Authorization": "Bearer ${TOOL_BRIDGE_AUTH}"},
			},
			GatewayServer: {
				Type: "http", URL: "http://127.0.0.1:2/mcp", Timeout: want,
				Headers: map[string]string{"Authorization": "Bearer ${MCP_GATEWAY_AUTH}"},
			},
		}, config.MCPServers, timeout)
	}
}

// harness.run runs droid exec with the prompt and the script after it as
// one argument.
func TestDroidHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "droid", nil, "droid", []string{"exec", "hello\n\ncontext"}, "")
}
