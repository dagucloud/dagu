// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The environment of the deployment can hold a route, a credential, a
// config, a permission or a source of the working directory of copilot in
// any letter case. The step drops them and keeps the shared cache of the
// CLI.
func TestCopilotEnvironment(t *testing.T) {
	t.Parallel()
	env := copilotEnvironment([]string{
		"PATH=/usr/bin",
		"COPILOT_CACHE_HOME=/var/cache/copilot",
		"COPILOT_GITHUB_TOKEN=token",
		"copilot_providers_config=/home/user/providers.json",
		"Copilot_Allow_All=true",
		"COPILOT_HOME=/home/user/.copilot",
		"GITHUB_COPILOT_PROMPT_MODE_REPO_HOOKS=true",
		"GITHUB_COPILOT_PROMPT_MODE_WORKSPACE_MCP=true",
		"Github_Copilot_Prompt_Mode_Extensions=true",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"COPILOT_CACHE_HOME=/var/cache/copilot",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"COPILOT_OFFLINE=true",
		"COPILOT_AUTO_UPDATE=false",
		"COPILOT_HOME=/tmp/home",
		"COPILOT_PROVIDER_API_KEY=the-secret",
	}, env)
}

// An attempt reads its prompt from stdin, so a prompt that starts with "-"
// is never an option, and its system text, as written, from a custom agent
// in its COPILOT_HOME. The model gets the built-in tools of the step and the
// tools of the bridge.
func TestCopilotCommand(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	command, err := copilotCommand(Input{
		ConfigDir: home,
		Files:     copilotTestFiles(home),
		Prompt:    "--help with the review",
		System:    "Be brief.\n$HOME @notes.md\n",
		Tools:     &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Read: true, Write: true, Edit: true}},
		Servers:   []Server{{Name: BridgeServer, Tools: []string{"lookup"}}},
	})
	require.NoError(t, err)

	assert.Equal(t, "--help with the review", string(command.Stdin))
	assert.Contains(t, command.Args, "--available-tools=view,create,apply_patch,edit,dagu-lookup")
	assert.Contains(t, command.Args, "--agent=dagu")
	// The CLI writes the token usage of its session where the command reads
	// it.
	require.NotNil(t, command.Usage)
	assert.Equal(t, filepath.Join(home, "usage.json"), command.Usage.Path)
	assert.Contains(t, strings.Join(command.Args, " "), "--usage-output-file "+command.Usage.Path)
	agent, err := os.ReadFile(filepath.Join(home, "agents", "dagu.agent.md"))
	require.NoError(t, err)
	assert.Equal(t, "---\nname: dagu\ndescription: The agent of a Dagu step\n---\nBe brief.\n$HOME @notes.md\n", string(agent))
}

// copilot takes a time limit of a year for a call of a tool of a loopback MCP
// server as none, and ends the call after 3 minutes. A server gets the
// timeout of its step up to copilotCallCeiling, and the ceiling with no
// timeout.
func TestCopilotDeliverCallTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		limit time.Duration
		want  int64
	}{
		{0, 2147483647},
		{90 * time.Second, 90000},
		{365 * 24 * time.Hour, 2147483647},
	} {
		dir := t.TempDir()
		_, err := copilotDeliver([]Server{{Name: BridgeServer, URL: "http://127.0.0.1:1/mcp", Secret: "s", CallTimeout: tc.limit}},
			copilotTestFiles(dir))
		require.NoError(t, err)
		data, err := os.ReadFile(filepath.Join(dir, "mcp-config.json"))
		require.NoError(t, err)
		var config struct {
			MCPServers map[string]copilotMCPServer `json:"mcpServers"`
		}
		require.NoError(t, json.Unmarshal(data, &config))
		assert.Equal(t, tc.want, config.MCPServers[BridgeServer].Timeout, tc.limit)
	}
}

// copilotTestFiles writes the files of an attempt into dir.
type copilotTestFiles string

func (dir copilotTestFiles) Private(name string, content []byte) (string, error) {
	path := filepath.Join(string(dir), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, content, 0o600)
}

func (dir copilotTestFiles) ReadOnly(name string, content []byte) (string, error) {
	path := filepath.Join(string(dir), name)
	return path, os.WriteFile(path, content, 0o400)
}

// harness.run passes the prompt to copilot with -p and the script on stdin.
func TestCopilotHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "copilot", nil, "copilot", []string{"-p", "hello"}, "context")
}
