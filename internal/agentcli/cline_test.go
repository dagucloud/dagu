// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The environment of the deployment can hold a config folder, a provider, a
// route and a key of cline in any letter case. The step drops them: the
// config folder is that of the attempt, and the relay secret is the key of
// each provider of the adapter.
func TestClineEnvironment(t *testing.T) {
	t.Parallel()
	env := clineEnvironment([]string{
		"PATH=/usr/bin",
		"CLINE_DIR=/home/user/.cline",
		"cline_provider=openrouter",
		"Cline_Telemetry_Disabled=0",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"OPENAI_API_KEY=key",
		"GOOGLE_GENERATIVE_AI_API_KEY=key",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CLINE_SESSION_BACKEND_MODE=local",
		"CLINE_TELEMETRY_DISABLED=1",
		"CLINE_NO_AUTO_UPDATE=1",
		"CLINE_TRUST_WORKSPACE=1",
		"CLINE_DIR=/tmp/home",
		"ANTHROPIC_API_KEY=the-secret",
		"OPENAI_API_KEY=the-secret",
		"GEMINI_API_KEY=the-secret",
	}, env)
}

// An attempt of cline gets its prompt on stdin and its settings in the data
// folder of its private folder, which is also its home folder: the settings
// turn off each tool of the CLI that the step does not turn on, the system
// text is a rule of the home folder, and the MCP settings hold the secret of
// each server with the time limit of the step. The skills of the step make
// the agent directory the config folder.
func TestClineCommand(t *testing.T) {
	t.Parallel()
	cli, ok := Lookup("cline")
	require.True(t, ok)
	home, agentDir := t.TempDir(), t.TempDir()
	files := clineTestFiles(home)
	attempt := Attempt{Options: map[string]any{"provider": "cline"}}
	cli.Model.Use(&attempt, Route{Model: "claude-sonnet", Effort: "high"})
	servers := []Server{
		{Name: BridgeServer, URL: "http://127.0.0.1:4243/mcp", Secret: "bridge-secret", CallTimeout: 90500 * time.Millisecond},
		{Name: GatewayServer, URL: "http://127.0.0.1:4244/mcp", Secret: "gateway-secret"},
	}
	delivery, err := cli.MCP.Deliver(servers, files)
	require.NoError(t, err)

	command, err := cli.Agent.Build(Input{
		Attempt: attempt, ConfigDir: home, Files: files, Prompt: "-review the notes",
		Model: "claude-sonnet", Effort: "high", System: "Be brief.",
		Tools:   &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true}},
		Servers: servers, MCP: delivery, AgentDir: agentDir,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		" ", "--json", "--act", "--auto-approve", "true",
		"--config", agentDir, "--data-dir", filepath.Join(home, "data"),
		"--model", "claude-sonnet", "--thinking", "high",
	}, command.Args)
	assert.Equal(t, "-review the notes", string(command.Stdin))
	assert.Contains(t, command.Env, "HOME="+home)
	assert.Contains(t, command.Env, "USERPROFILE="+home)

	var settings struct {
		DisabledTools []string `json:"disabledTools"`
	}
	readClineTestJSON(t, filepath.Join(home, "data/settings/global-settings.json"), &settings)
	assert.NotContains(t, settings.DisabledTools, "read_files")
	assert.NotContains(t, settings.DisabledTools, "skills")
	assert.Contains(t, settings.DisabledTools, "editor")
	assert.Contains(t, settings.DisabledTools, "run_commands")

	rule, err := os.ReadFile(filepath.Join(home, "Documents/Cline/Rules/system.md"))
	require.NoError(t, err)
	assert.Equal(t, "---\nname: system\n---\nBe brief.", string(rule))

	var mcp struct {
		MCPServers map[string]clineMCPServer `json:"mcpServers"`
	}
	readClineTestJSON(t, filepath.Join(home, "data/settings/cline_mcp_settings.json"), &mcp)
	assert.Equal(t, clineMCPServer{
		Type: "streamableHttp", URL: "http://127.0.0.1:4243/mcp",
		Headers: map[string]string{"Authorization": "Bearer bridge-secret"}, Timeout: 91,
	}, mcp.MCPServers[BridgeServer])
	assert.Equal(t, int64(clineMaxCallSec), mcp.MCPServers[GatewayServer].Timeout)
}

// clineTestFiles writes the private files of an attempt in its folder, as
// the engine writes them in the private folder of the attempt.
type clineTestFiles string

func (dir clineTestFiles) Private(name string, content []byte) (string, error) {
	path := filepath.Join(string(dir), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, content, 0o600)
}

func (dir clineTestFiles) ReadOnly(string, []byte) (string, error) {
	panic("cline writes no read-only file")
}

func readClineTestJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, v))
}

// harness.run gives cline the prompt and the script on stdin, so a prompt
// of one word reaches it, with " " as the prompt argument that makes the
// CLI read stdin.
func TestClineHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "cline", map[string]any{"model": "model-id"}, "cline", []string{" ", "--model", "model-id"}, "hello\n\ncontext")
}
