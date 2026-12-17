// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// gooseFiles is the Files of an attempt in a test, which writes each file
// to dir.
type gooseFiles struct{ dir string }

func (f gooseFiles) Private(name string, content []byte) (string, error) {
	path := filepath.Join(f.dir, name)
	return path, os.WriteFile(path, content, 0o600)
}

func (f gooseFiles) ReadOnly(name string, content []byte) (string, error) {
	path := filepath.Join(f.dir, name)
	return path, os.WriteFile(path, content, 0o400)
}

// goose renders its whole recipe as a template, so the recipe of an attempt
// holds no template tag, and the YAML reader of goose, as JSON, gets the
// prompt and the system text as the step wrote them. The recipe is the only
// source of the extensions: the built-in tools of the step and each loopback
// MCP server with its secret in a header.
func TestGooseCommand(t *testing.T) {
	t.Parallel()
	turns := 3
	in := Input{
		ConfigDir: "/attempt/config",
		AgentDir:  "/attempt/agent",
		Files:     gooseFiles{dir: t.TempDir()},
		Prompt:    "Use {{ x }} and {% if y %}z{% endif %} {# c #}\n\"quoted\" C:\\dir",
		Model:     "gpt-5",
		System:    "Be brief {{ s }}",
		Tools:     &ir.AgentCLIConfig{Builtin: &ir.BuiltinTools{Write: true}},
		Servers: []Server{{
			Name: BridgeServer, URL: "http://127.0.0.1:4242/mcp", Secret: "bridge-secret",
			CallTimeout: 90500 * time.Millisecond,
		}},
		MaxTurns:   &turns,
		SchemaJSON: `{"type":"object","properties":{"v":{"type":"string","description":"{{ d }}"}}}`,
	}
	command, err := gooseCommand(in)
	require.NoError(t, err)
	require.Len(t, command.Args, 10)
	recipePath := command.Args[5]
	assert.Equal(t, []string{
		"run", "--no-session", "--output-format", "stream-json", "--recipe", recipePath,
		"--model", "gpt-5", "--max-turns", "3",
	}, command.Args)
	assert.Equal(t, []string{
		"GOOSE_MODE=auto", "CONTEXT_FILE_NAMES=[]", "GOOSE_DISABLE_SESSION_NAMING=true", "HOME=/attempt/agent",
	}, command.Env)

	recipe, err := os.ReadFile(recipePath)
	require.NoError(t, err)
	assert.NotRegexp(t, `\{[{%#]`, string(recipe))
	assert.JSONEq(t, `{
		"version": "1.0.0",
		"title": "Dagu agent.run",
		"description": "An attempt of an agent.run step of Dagu",
		"instructions": "Be brief {{ s }}",
		"prompt": "Use {{ x }} and {% if y %}z{% endif %} {# c #}\n\"quoted\" C:\\dir",
		"extensions": [
			{"type": "platform", "name": "developer", "available_tools": ["write"]},
			{"type": "streamable_http", "name": "dagu", "uri": "http://127.0.0.1:4242/mcp",
			 "headers": {"Authorization": "Bearer bridge-secret"}, "timeout": 91}
		],
		"response": {"json_schema": {"type": "object", "properties": {"v": {"type": "string", "description": "{{ d }}"}}}}
	}`, string(recipe))
}

// The environment of the deployment can give goose another provider, host,
// key, config, or thinking effort in any letter case. The step drops them,
// and the key of each provider that the adapter selects is the relay
// secret.
func TestGooseEnvironment(t *testing.T) {
	t.Parallel()
	env := gooseEnvironment([]string{
		"PATH=/usr/bin",
		"GOOSE_PROVIDER=databricks",
		"goose_lead_model=gpt-4o",
		"OPENAI_API_KEY=key",
		"Openai_Host=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=key",
		"Claude_Thinking_Type=disabled",
		"GEMINI3_THINKING_LEVEL=low",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, Route{BaseURL: "http://127.0.0.1:4242"}, "the-secret", "/tmp/root")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"GOOSE_PATH_ROOT=/tmp/root",
		"GOOSE_DISABLE_KEYRING=1",
		"ANTHROPIC_API_KEY=the-secret",
		"OPENAI_API_KEY=the-secret",
	}, env)
}

// harness.run runs goose run with the prompt and the script after it as
// --text, quietly.
func TestGooseHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "goose", nil, "goose", []string{"run", "--text", "hello\n\ncontext", "--quiet"}, "")
}
