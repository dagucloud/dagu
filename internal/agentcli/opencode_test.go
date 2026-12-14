// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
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
// opencode through the AI SDK package of that protocol, at the path that
// the relay serves its operations under. A model without an effort
// declares nothing, so opencode keeps its defaults, and a model with one
// lists it, since opencode applies only an effort that the model lists.
func TestOpenCodeConfig(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]struct{ npm, baseURL string }{
		connection.ProtocolAnthropicMessages: {npm: "@ai-sdk/anthropic", baseURL: "http://127.0.0.1:4242/v1"},
		connection.ProtocolOpenAIChat:        {npm: "@ai-sdk/openai-compatible", baseURL: "http://127.0.0.1:4242"},
	}
	for protocol, want := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			dagu := openCodeProviderOf(t, openCodeConfig(protocol, "http://127.0.0.1:4242", map[string]any{"model": "dagu/claude-sonnet-4-6"}))
			assert.Equal(t, want.npm, dagu.Package)
			assert.Equal(t, want.baseURL, dagu.Settings.BaseURL)
			assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {}}, dagu.Models)
		})
	}
	dagu := openCodeProviderOf(t, openCodeConfig(connection.ProtocolAnthropicMessages, "http://127.0.0.1:4242",
		map[string]any{"model": "dagu/claude-sonnet-4-6#high"}))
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
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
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
		env := openCodeConfig(connection.ProtocolAnthropicMessages, "http://127.0.0.1:4242", map[string]any{"model": "dagu/" + model})
		content := strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
		assert.NotContains(t, content, model)
		assert.Equal(t, 1, strings.Count(content, "{env:"), "only the adapter's own apiKey is a reference")
		assert.Equal(t, map[string]map[string]any{model: {}}, parseOpenCodeContent(t, content).Providers["dagu"].Models)
	}
}
