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

// The environment of the deployment can hold a home, a permission preset, a
// route, and a key of dsh in any letter case. The step drops them for the
// config directory of the attempt and the relay secret, and an empty
// DEEPSEEK_API_KEY keeps a .env file of the working directory from setting
// the key.
func TestDeepseekEnvironment(t *testing.T) {
	t.Parallel()
	env := deepseekEnvironment([]string{
		"PATH=/usr/bin",
		"DSH_HOME=/home/user/.dsh",
		"dsh_home=/home/user/.dsh",
		"Dsh_Permission_Mode=danger-full-access",
		"DSH_TELEMETRY_DISABLED=1",
		"DEEPSEEK_API_KEY=sk-user",
		"DeepSeek_Base_Url=http://egress-proxy:8080",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"DSH_TELEMETRY_DISABLED=1",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"DSH_HOME=/tmp/home",
		"DEEPSEEK_API_KEY=",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// The patch layer of DSH_HOME routes the model of the step to the relay,
// which names the version of the Gemini API in its base URL, with the
// effort of the step and no retry of the CLI's own.
func TestDeepseekConfig(t *testing.T) {
	t.Parallel()
	files := deepseekConfig(Route{
		Protocol: connection.ProtocolGeminiGenerateContent, BaseURL: "http://127.0.0.1:4242", Model: "gemini-3-pro", Effort: "xhigh",
	})
	assert.JSONEq(t, `[
		{"insert":[{"id":"dagu-route","name":"@deepseek-ai/dsh-llm-pi-ai/provider","config":{
			"provider":"dagu","api":"google-generative-ai","baseURL":"http://127.0.0.1:4242/v1beta",
			"apiKeyEnv":"MODEL_RELAY_API_KEY","retryPolicy":{"mode":"normal","maxRetries":0},
			"models":[{"id":"gemini-3-pro","reasoningEfforts":{"xhigh":"xhigh"}}]}}]},
		{"id":"agent-default-model","config":{"provider":"dagu","model":"gemini-3-pro","reasoningEffort":"xhigh"}}
	]`, string(files["cordis.patch.yml"]))
}

// harness.run passes the prompt after "--", so dsh takes a prompt that
// starts with "-" as the prompt, not as an option.
func TestDeepseekHarnessPrompt(t *testing.T) {
	t.Parallel()
	cli, ok := Lookup("deepseek")
	require.True(t, ok)
	args, stdin, err := cli.Harness.Args(Attempt{Options: map[string]any{"json": true}}, "-fix the build", "")
	require.NoError(t, err)
	assert.Nil(t, stdin)
	assert.Equal(t, []string{"--profile", "headless", "--json", "--", "-fix the build"}, args)
}

// An attempt passes its patch layers before the options of the headless
// app, since the launcher of dsh reads --patch only there, and its prompt
// on stdin after "-- -". The layer of the attempt turns on the file tools
// and the search of the step and the skills of its agent directory, and the
// layer of the MCP servers gives each its secret and its time limit.
func TestDeepseekCommand(t *testing.T) {
	t.Parallel()
	files := memFiles{}
	servers := []Server{{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s1", CallTimeout: 90*time.Second + 1}}
	delivery, err := deepseekDeliver(servers, files)
	require.NoError(t, err)

	command, err := deepseekCommand(Input{
		Files: files, Prompt: "-review {{ x }}", AgentDir: "/attempt/agent",
		Tools:   &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Search: true}},
		Servers: servers, MCP: delivery,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"--profile", "headless", "--patch", "/read-only/mcp.yml", "--patch", "/read-only/dagu.yml",
		"--approval-policy", "never", "--json", "--", "-",
	}, command.Args)
	assert.Equal(t, "-review {{ x }}", string(command.Stdin))

	var rows []struct {
		ID       string          `json:"id"`
		Config   json.RawMessage `json:"config"`
		Disabled bool            `json:"disabled"`
	}
	require.NoError(t, json.Unmarshal(files["dagu.yml"], &rows))
	configs, disabled := map[string]string{}, map[string]bool{}
	for _, row := range rows {
		configs[row.ID], disabled[row.ID] = string(row.Config), row.Disabled
	}
	assert.JSONEq(t, `{"read":true,"readImage":false,"write":false,"edit":false,"applyPatch":false}`, configs["tool-fs"])
	skillDirs, err := json.Marshal([]string{filepath.Join("/attempt/agent", "skills")})
	require.NoError(t, err)
	assert.JSONEq(t, `{"includeDefaultRoots":false,"watch":false,"customSkillDirs":`+string(skillDirs)+`}`, configs["skill-filesystem"])
	assert.False(t, disabled["tool-fs-search"] || disabled["tool-skill"])
	assert.True(t, disabled["tool-bash"] && disabled["tool-web"] && disabled["session-title-llm"])

	assert.JSONEq(t, `[{"insert":[{"id":"mcp-dagu","name":"@deepseek-ai/dsh-mcp-client","config":{
		"serverName":"dagu","transport":"streamable-http","url":"http://127.0.0.1:1/mcp",
		"headers":{"Authorization":"Bearer s1"},"failOnStartupError":true,"toolCallTimeoutMs":90001}}]}]`,
		string(files["mcp.yml"]))
}

// The args of an agent.run step come after the options of the launcher of
// dsh, which stops reading them at the first option it does not know.
func TestDeepseekStepArgs(t *testing.T) {
	t.Parallel()
	files := memFiles{}
	delivery, err := deepseekDeliver(nil, files)
	require.NoError(t, err)
	command, err := deepseekCommand(Input{Files: files, Prompt: "review", MCP: delivery, Args: []string{"--verbose"}})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"--profile", "headless", "--patch", "/read-only/dagu.yml",
		"--verbose", "--approval-policy", "never", "--json", "--", "-",
	}, command.Args)
}

// harness.run passes --patch before every other option of dsh, which
// stops reading --patch at the first option it does not know.
func TestDeepseekHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "deepseek", map[string]any{"patch": "overlay.yml", "json": true}, "dsh",
		[]string{"--profile", "headless", "--patch", "overlay.yml", "--json", "--", "hello\n\ncontext"}, "")
}
