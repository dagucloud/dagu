// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// piProviders is the part of models.json that the adapter writes.
type piProviders struct {
	Providers map[string]struct {
		BaseURL string           `json:"baseUrl"`
		API     string           `json:"api"`
		Models  []map[string]any `json:"models"`
	} `json:"providers"`
}

func parsePiModels(t *testing.T, content []byte) piProviders {
	t.Helper()
	var parsed piProviders
	require.NoError(t, json.Unmarshal(content, &parsed), string(content))
	return parsed
}

// The provider dagu speaks the protocol that the connection serves for pi
// through the API type of that protocol, at the relay's root, where the
// clients of pi add the paths of their operations. pi expands variables
// and runs commands in the key and the headers of models.json only, so a
// model ID that a run sets reaches the CLI as written.
func TestPiModels(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]string{
		connection.ProtocolAnthropicMessages: "anthropic-messages",
		connection.ProtocolOpenAIResponses:   "openai-responses",
		connection.ProtocolOpenAIChat:        "openai-completions",
	}
	for protocol, api := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			config := piConfig(Route{Protocol: protocol, BaseURL: "http://127.0.0.1:4242", Model: "$HOME"})
			dagu := parsePiModels(t, config["models.json"]).Providers["dagu"]
			assert.Equal(t, api, dagu.API)
			assert.Equal(t, "http://127.0.0.1:4242", dagu.BaseURL)
			assert.Equal(t, []map[string]any{{"id": "$HOME"}}, dagu.Models)
		})
	}
}

// The environment of the deployment can name another agent folder of pi,
// directly or through its package folder, and another session folder, in
// any letter case. The step drops them, and the config directory of the
// attempt is the agent folder.
func TestPiEnvironment(t *testing.T) {
	t.Parallel()
	env := piEnvironment([]string{
		"PATH=/usr/bin",
		"PI_CODING_AGENT_DIR=/home/user/.pi/agent",
		"pi_package_dir=/opt/pi",
		"Pi_Coding_Agent_Session_Dir=/home/user/.pi/sessions",
		"PI_OFFLINE=1",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/config")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"PI_OFFLINE=1",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"PI_CODING_AGENT_DIR=/tmp/config",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// memFiles keeps the files of an attempt by name.
type memFiles map[string][]byte

func (f memFiles) Private(name string, content []byte) (string, error) {
	f[name] = content
	return "/config/" + name, nil
}

func (f memFiles) ReadOnly(name string, content []byte) (string, error) {
	f[name] = content
	return "/read-only/" + name, nil
}

// An attempt of pi on its model connection runs the prompt in JSON mode
// with the adapter's options, the system text as a file, and only the
// built-in tools of the step and the tools of the loopback MCP servers. A
// prompt that starts with "/" gets a leading space, so pi runs no command.
func TestPiCommand(t *testing.T) {
	t.Parallel()
	attempt := Attempt{Options: map[string]any{}}
	usePiConnection(&attempt, Route{Model: "claude-sonnet-4-6", Effort: "high"})
	servers := []Server{{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp"}, {Name: GatewayServer, URL: "http://127.0.0.1:2/mcp"}}
	delivery, err := piDeliver(servers, memFiles{})
	require.NoError(t, err)

	files := memFiles{}
	command, err := piCommand(Input{
		Attempt: attempt, Files: files, Prompt: "/review the diff", System: "Be brief.",
		Tools:   &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Edit: true}},
		Servers: servers, MCP: delivery,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"--mode", "json", "--no-session", "--offline", "--no-prompt-templates", "--no-extensions",
		"--extension", "builtin:mcp", "--provider", "dagu",
		"--model", "claude-sonnet-4-6", "--no-approve", "--no-context-files", "--no-skills", "--thinking", "high",
		"--append-system-prompt", "/read-only/system.md",
		"--tools", "read,edit,mcp__dagu__*,mcp__dagu_gateway__*",
		"--", " /review the diff",
	}, command.Args)
	assert.Equal(t, "Be brief.", string(files["system.md"]))
	assert.Nil(t, command.Stdin)
}

// pi needs rg and fd for its tools grep and find, and cannot download
// them, so a step with search fails before pi starts while one is missing.
func TestPiCommandSearch(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := piCommand(Input{Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Search: true}}})
	require.ErrorContains(t, err, "runs rg, which is not on the PATH")
}

// The mcp.json of an attempt gives the model each tool of the bridge
// directly, with the secret in a variable. A call may last as long as the
// step: pi keeps no limit of 2147484 seconds or more, and never connects
// to a server with one.
func TestPiDeliver(t *testing.T) {
	t.Parallel()
	for timeout, want := range map[time.Duration]int64{
		0:                     86400,
		90*time.Second + 1:    91,
		1000 * 24 * time.Hour: 2147483,
	} {
		files := memFiles{}
		delivery, err := piDeliver([]Server{{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", CallTimeout: timeout}}, files)
		require.NoError(t, err)
		assert.Equal(t, []string{"TOOL_BRIDGE_AUTH=s1"}, delivery.Env)

		var config struct {
			MCPServers map[string]piMCPServer `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal(files["mcp.json"], &config))
		assert.Equal(t, map[string]piMCPServer{BridgeServer: {
			URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "Bearer ${TOOL_BRIDGE_AUTH}"},
			Exposure: "direct", Timeout: want,
		}}, config.MCPServers, timeout)
	}
}

// harness.run runs pi with -p and the prompt after "--", with the script
// after it. A prompt that starts with "/" gets a leading space, so pi runs
// no command.
func TestPiHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "pi", nil, "pi", []string{"-p", "--", "hello\n\ncontext"}, "")
	args, _, err := piHarness.Args(Attempt{}, "/review the diff", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"-p", "--", " /review the diff"}, args)
}
