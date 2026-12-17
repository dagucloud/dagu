// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The environment of the deployment can give gemini another route, key or
// system prompt in any letter case. The step drops them, and sets each
// variable of the route, so a .env file that the CLI finds sets none.
func TestGeminiEnvironment(t *testing.T) {
	t.Parallel()
	env := geminiEnvironment([]string{
		"PATH=/usr/bin",
		"GEMINI_API_KEY=user-key",
		"google_application_credentials=/home/user/adc.json",
		"Gemini_System_Md=/home/user/system.md",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/config")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"GEMINI_CLI_HOME=/tmp/config",
		"GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:4242",
		"GOOGLE_GENAI_API_VERSION=v1beta",
		"GEMINI_API_KEY=the-secret",
		"GEMINI_CLI_CUSTOM_HEADERS=",
		"GEMINI_CLI_SYSTEM_SETTINGS_PATH=" + filepath.Join("/tmp/config", "system-settings.json"),
		"GEMINI_CLI_SYSTEM_DEFAULTS_PATH=" + filepath.Join("/tmp/config", "system-defaults.json"),
	}, env)
}

// geminiSettingsView is the part of the settings of an attempt that the
// tests read.
type geminiSettingsView struct {
	Security struct {
		Auth struct {
			SelectedType string `json:"selectedType"`
		} `json:"auth"`
	} `json:"security"`
	Privacy struct {
		UsageStatisticsEnabled bool `json:"usageStatisticsEnabled"`
	} `json:"privacy"`
	Model struct {
		MaxSessionTurns *int `json:"maxSessionTurns"`
	} `json:"model"`
	Tools struct {
		Core []string `json:"core"`
	} `json:"tools"`
	MCPServers   map[string]geminiMCPServer `json:"mcpServers"`
	ModelConfigs struct {
		CustomOverrides []struct {
			Match       map[string]string `json:"match"`
			ModelConfig struct {
				Model                 string `json:"model"`
				GenerateContentConfig struct {
					ThinkingConfig struct {
						ThinkingLevel string `json:"thinkingLevel"`
					} `json:"thinkingConfig"`
				} `json:"generateContentConfig"`
			} `json:"modelConfig"`
		} `json:"customOverrides"`
	} `json:"modelConfigs"`
}

func parseGeminiSettings(t *testing.T, content []byte) geminiSettingsView {
	t.Helper()
	var settings geminiSettingsView
	require.NoError(t, json.Unmarshal(content, &settings), string(content))
	return settings
}

// An attempt of gemini on its model connection reads the prompt from stdin
// in a home of its own. Its settings authenticate with the Gemini API key,
// send no usage statistics, name the model of the step in each request, give
// the effort as the thinking level, keep the turn limit, and offer only the
// built-in tools of the step and the tools of the loopback MCP servers, whose
// secrets stay in the environment. The system text is the file GEMINI.md
// there, and the shell patterns are a policy, where no variable expands.
func TestGeminiCommand(t *testing.T) {
	t.Parallel()
	route := Route{
		Protocol: connection.ProtocolGeminiGenerateContent, BaseURL: "http://127.0.0.1:4242",
		Model: "gemini-3-pro-preview", Effort: "medium",
	}
	attempt := Attempt{Options: map[string]any{}}
	useGeminiConnection(&attempt, route)
	files := memFiles{}
	for name, content := range geminiConfig(route) {
		_, err := files.Private(name, content)
		require.NoError(t, err)
	}
	servers := []Server{
		{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", CallTimeout: 90*time.Second + 1},
		{Name: GatewayServer, URL: "http://127.0.0.1:2/mcp", Secret: "s2"},
	}
	delivery, err := geminiDeliver(servers, files)
	require.NoError(t, err)
	assert.Equal(t, []string{"TOOL_BRIDGE_AUTH=s1", "MCP_GATEWAY_AUTH=s2"}, delivery.Env)

	turns := 4
	command, err := geminiCommand(Input{
		Attempt: attempt, ConfigDir: "/config", Files: files,
		Prompt: "-review $HOME", Model: "gemini-3-pro-preview", Effort: "medium", System: "Be brief.",
		Tools: &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Shell: &ir.BuiltinShell{
			Allow: []string{"git diff *", "echo $HOME"}, Deny: []string{"git diff --output *"},
		}}},
		Servers: servers, MCP: delivery, MaxTurns: &turns,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"--output-format", "stream-json", "--skip-trust", "--model", "gemini-3-pro-preview"}, command.Args)
	assert.Equal(t, []string{"GEMINI_CLI_HOME=" + filepath.Join("/config", "agent"), "GEMINI_SYSTEM_MD=false"}, command.Env)
	assert.Equal(t, "-review $HOME", string(command.Stdin))

	for _, name := range []string{".gemini/settings.json", "agent/.gemini/settings.json"} {
		settings := parseGeminiSettings(t, files[name])
		assert.Equal(t, "gemini-api-key", settings.Security.Auth.SelectedType, name)
		assert.False(t, settings.Privacy.UsageStatisticsEnabled, name)
		overrides := settings.ModelConfigs.CustomOverrides
		require.Len(t, overrides, 2, name)
		assert.Equal(t, "gemini-3-pro-preview", overrides[0].ModelConfig.Model, name)
		assert.Equal(t, "MEDIUM", overrides[1].ModelConfig.GenerateContentConfig.ThinkingConfig.ThinkingLevel, name)
	}
	settings := parseGeminiSettings(t, files["agent/.gemini/settings.json"])
	assert.Equal(t, &turns, settings.Model.MaxSessionTurns)
	assert.Equal(t, []string{"read_file", "run_shell_command", "mcp_dagu_*", "mcp_dagu-gateway_*"}, settings.Tools.Core)
	assert.Equal(t, map[string]geminiMCPServer{
		"dagu": {HTTPURL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "Bearer $TOOL_BRIDGE_AUTH"}, Timeout: 90001},
		"dagu-gateway": {HTTPURL: "http://127.0.0.1:2/mcp", Headers: map[string]string{"Authorization": "Bearer $MCP_GATEWAY_AUTH"},
			Timeout: 2147483647},
	}, settings.MCPServers)
	assert.Equal(t, "Be brief.", string(files["agent/.gemini/GEMINI.md"]))
	assert.Equal(t, `[[rule]]
toolName = "run_shell_command"
commandPrefix = ["git diff --output"]
decision = "deny"
priority = 999

[[rule]]
toolName = "run_shell_command"
commandPrefix = ["git diff", "echo $HOME"]
decision = "allow"
priority = 998

[[rule]]
toolName = "run_shell_command"
decision = "deny"
priority = 997

`, string(files["agent/.gemini/policies/dagu.toml"]))
}

// harness.run passes the prompt to gemini with -p, trusts the working
// directory for the run, and passes the script on stdin.
func TestGeminiHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "gemini", nil, "gemini", []string{"-p", "hello", "--skip-trust"}, "context")
}
