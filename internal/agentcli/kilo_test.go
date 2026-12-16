// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// kiloSubstitution is a reference of the config of kilo to a variable or a
// file, which the CLI replaces in the text of the config before it reads
// the JSON.
var kiloSubstitution = regexp.MustCompile(`\{(env|file):[^}]*\}`)

// kiloRead returns the config that kilo reads from text, with "substituted"
// for each reference to a variable or a file.
func kiloRead(t *testing.T, text string) map[string]any {
	t.Helper()
	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(kiloSubstitution.ReplaceAllString(text, "substituted")), &config), text)
	return config
}

// kiloEnv returns the value of the variable name of env.
func kiloEnv(env []string, name string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}

// The provider dagu speaks the protocol that the connection serves for kilo
// through the AI SDK package of that protocol, with the relay secret from a
// variable. The effort of the step is a variant of the model that sets the
// effort option of the package. The model ID, which a run can set, reaches
// the CLI as written.
func TestKiloConfig(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]map[string]any{
		connection.ProtocolAnthropicMessages: {
			"npm": "@ai-sdk/anthropic", "baseURL": "http://127.0.0.1:4242/v1", "effort": map[string]any{"effort": "high"},
		},
		connection.ProtocolOpenAIResponses: {
			"npm": "@ai-sdk/openai", "baseURL": "http://127.0.0.1:4242", "effort": map[string]any{"reasoningEffort": "high"},
		},
		connection.ProtocolGeminiGenerateContent: {
			"npm": "@ai-sdk/google", "baseURL": "http://127.0.0.1:4242/v1beta",
			"effort": map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": "high"}},
		},
		connection.ProtocolOpenAIChat: {
			"npm": "@ai-sdk/openai-compatible", "baseURL": "http://127.0.0.1:4242", "effort": map[string]any{"reasoningEffort": "high"},
		},
	}
	for protocol, want := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			config := kiloConfig(Route{Protocol: protocol, BaseURL: "http://127.0.0.1:4242", Model: "{env:HOME}", Effort: "high"})
			require.Len(t, config, 1)
			content, ok := strings.CutPrefix(config[0], "KILO_CONFIG_CONTENT=")
			require.True(t, ok, config[0])

			read := kiloRead(t, content)
			assert.Equal(t, []any{"dagu"}, read["enabled_providers"])
			assert.Equal(t, map[string]any{"dagu": map[string]any{
				"npm":     want["npm"],
				"options": map[string]any{"baseURL": want["baseURL"], "apiKey": "substituted"},
				"models":  map[string]any{"{env:HOME}": map[string]any{"variants": map[string]any{"high": want["effort"]}}},
			}}, read["provider"])
		})
	}
}

// The environment of the deployment can name another config, config folder
// or login of kilo, in any letter case. The step drops them, but the
// permission rules, and the config folder of the attempt is each home of
// the CLI.
func TestKiloEnvironment(t *testing.T) {
	t.Parallel()
	env := kiloEnvironment([]string{
		"PATH=/usr/bin",
		"KILO_CONFIG=/home/user/kilo.json",
		"kilo_config_dir=/home/user/.kilo",
		"Kilo_Config_Content={}",
		"KILO_PERMISSION={\"bash\":\"deny\"}",
		"XDG_CONFIG_HOME=/home/user/.config",
		"Model_Relay_Api_Key=stale",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/config")

	for _, name := range []string{"KILO_CONFIG", "kilo_config_dir", "Kilo_Config_Content", "Model_Relay_Api_Key"} {
		assert.False(t, slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, name+"=") }), name)
	}
	assert.Equal(t, "/usr/bin", kiloEnv(env, "PATH"))
	assert.Equal(t, `{"bash":"deny"}`, kiloEnv(env, "KILO_PERMISSION"))
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		assert.Equal(t, "/tmp/config", kiloEnv(env, name), name)
	}
	assert.Equal(t, "1", kiloEnv(env, "KILO_DISABLE_PROJECT_CONFIG"))
	assert.Equal(t, "1", kiloEnv(env, "KILO_NO_DAEMON"), "kilo run attaches to no daemon of the user")
	assert.Equal(t, "the-secret", kiloEnv(env, "MODEL_RELAY_API_KEY"))
}

// An attempt of kilo runs the prompt, as written, with the agent dagu of the
// config file of the attempt, and the model and the variant of the adapter.
// The agent keeps the system text as written, and turns on the built-in
// tools of the step and the tools of the loopback MCP servers: kilo takes
// the last rule that matches, so each other tool stays denied, a deny
// pattern of the shell wins over an allow pattern, and each call that kilo
// would ask about is denied. The file names the variables that hold the
// secrets of the servers.
func TestKiloCommand(t *testing.T) {
	t.Parallel()
	attempt := Attempt{Options: map[string]any{}}
	useKiloConnection(&attempt, Route{Model: "claude-sonnet-4-6", Effort: "high"})
	servers := []Server{
		{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", CallTimeout: 90*time.Second + 1},
		{Name: GatewayServer, URL: "http://127.0.0.1:2/mcp", Secret: "s2"},
	}
	files := memFiles{}
	delivery, err := kiloDeliver(servers, files)
	require.NoError(t, err)

	command, err := kiloCommand(Input{
		Attempt: attempt, ConfigDir: "/config", Files: files,
		Prompt: "-review {env:HOME}", System: "Answer in {env:LANG}.",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{
			Read: true, Shell: &ir.BuiltinShell{Allow: []string{"git *"}, Deny: []string{"git push *"}},
		}},
		Servers: servers, MCP: delivery,
	})
	require.NoError(t, err)
	args := command.Args
	assert.Equal(t, "-review {env:HOME}", args[len(args)-1])
	assert.Equal(t, "--", args[len(args)-2])
	for flag, value := range map[string]string{"--agent": "dagu", "--model": "dagu/claude-sonnet-4-6", "--variant": "high", "--format": "json"} {
		at := slices.Index(args, flag)
		require.GreaterOrEqual(t, at, 0, flag)
		assert.Equal(t, value, args[at+1], flag)
	}
	assert.Nil(t, command.Stdin)
	assert.Equal(t, "/read-only/kilo.json", kiloEnv(command.Env, "KILO_CONFIG"))
	assert.Equal(t, "/config", kiloEnv(command.Env, "HOME"))
	assert.Equal(t, "s1", kiloEnv(delivery.Env, "TOOL_BRIDGE_AUTH"))
	assert.Equal(t, "s2", kiloEnv(delivery.Env, "MCP_GATEWAY_AUTH"))

	assert.Equal(t, `{"snapshot":false,"agent":{"title":{"disable":true},"dagu":{"mode":"primary",`+
		`"prompt":"Answer in \u007benv:LANG\u007d.",`+
		`"permission":{"*":"deny","external_directory":"deny","dagu_*":"allow","dagu-gateway_*":"allow",`+
		`"read":{"*":"allow","*.env":"deny","*.env.*":"deny","*.env.example":"allow"},`+
		`"bash":{"git *":"allow","git push *":"deny"}}}},`+
		`"mcp":{"dagu":{"type":"remote","url":"http://127.0.0.1:1/mcp","oauth":false,"timeout":90001,`+
		`"headers":{"Authorization":"Bearer {env:TOOL_BRIDGE_AUTH}"}},`+
		`"dagu-gateway":{"type":"remote","url":"http://127.0.0.1:2/mcp","oauth":false,"timeout":2147483647,`+
		`"headers":{"Authorization":"Bearer {env:MCP_GATEWAY_AUTH}"}}}}`, string(files["kilo.json"]))
}

// harness.run runs kilo run with the prompt after "--", so a prompt that
// starts with "-" is no option, and the script on stdin.
func TestKiloHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "kilo", nil, "kilo", []string{"run", "--auto", "--", "hello"}, "context")
}
