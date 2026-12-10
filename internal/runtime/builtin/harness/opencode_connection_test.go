// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// newOpenCodeRun is newClaudeRun for the fake opencode.
func newOpenCodeRun(t *testing.T, config map[string]any, allowedModels ...string) *cliRun {
	t.Helper()
	run, err := setUpCLI(t, "opencode", config, allowedModels)
	require.NoError(t, err)
	return run
}

// openCodeContent is the part of OPENCODE_CONFIG_CONTENT that the adapter
// writes.
type openCodeContent struct {
	EnabledProviders []string `json:"enabled_providers"`
	Provider         map[string]struct {
		NPM     string `json:"npm"`
		Options struct {
			BaseURL string `json:"baseURL"`
			APIKey  string `json:"apiKey"`
		} `json:"options"`
		Models map[string]map[string]any `json:"models"`
	} `json:"provider"`
}

func parseOpenCodeContent(t *testing.T, content string) openCodeContent {
	t.Helper()
	var parsed openCodeContent
	require.NoError(t, json.Unmarshal([]byte(content), &parsed), content)
	return parsed
}

// complete sends a Chat Completions request to the relay at baseURL as
// opencode would on openai-chat, with the relay secret as its bearer key.
func complete(t *testing.T, baseURL, secret, model string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/chat/completions", strings.NewReader(`{"model":"`+model+`","stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	return resp
}

// An attempt of opencode on a model connection has the provider dagu of
// OPENCODE_CONFIG_CONTENT as its only provider, which points at the relay
// of its attempt and reads the relay secret from a variable. Its config
// and data homes are a folder of its own that holds nothing, and it loads
// no project config. It gets the model of the DAG's llm block as a model of
// dagu, its effort as the variant, and no connection or effort flag. A
// request with the relay secret reaches the provider with the connection's
// key, and the relay and the folder end with the attempt (Spec 093
// "Adapters").
func TestOpenCodeConnection(t *testing.T) {
	t.Parallel()
	run := newOpenCodeRun(t, map[string]any{"provider": "opencode", "connection": "anthropic-main", "effort": "high"})
	env, done := run.start(t, run.ctx)

	content := parseOpenCodeContent(t, env["OPENCODE_CONFIG_CONTENT"])
	assert.Equal(t, []string{"dagu"}, content.EnabledProviders)
	dagu := content.Provider["dagu"]
	baseURL, secret := dagu.Options.BaseURL, env["MODEL_RELAY_API_KEY"]
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Equal(t, "@ai-sdk/openai-compatible", dagu.NPM)
	assert.Equal(t, "{env:MODEL_RELAY_API_KEY}", dagu.Options.APIKey)
	assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {"reasoning": true}}, dagu.Models,
		"opencode applies a variant only to a model that reasons")
	args := run.file(t, "args")
	assert.Equal(t, "run\nReview.\n--model\ndagu/claude-sonnet-4-6\n--variant\nhigh\n", args)
	assert.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, args, secret)
	assert.NotContains(t, env["OPENCODE_CONFIG_CONTENT"], secret)
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	for _, name := range []string{"OPENCODE_API_KEY", "OPENCODE_AUTH_CONTENT", "OPENCODE_CONFIG_DIR", "Opencode_Config_Content"} {
		assert.NotContains(t, env, name)
	}
	assert.Equal(t, `{"bash":"deny"}`, env["OPENCODE_PERMISSION"], "permission rules change no route or credential")
	assert.Equal(t, "1", env["OPENCODE_DISABLE_PROJECT_CONFIG"])
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])
	home := env["XDG_DATA_HOME"]
	assert.NotEqual(t, "/home/user/.local/share", home)
	assert.Equal(t, home, env["XDG_CONFIG_HOME"])
	assert.Empty(t, run.file(t, "config"), "the homes hold no login and no config")

	resp := complete(t, baseURL, secret, "claude-sonnet-4-6")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	select {
	case key := <-run.keys:
		assert.Equal(t, connectionKey, key, "the provider gets the connection's key")
	case <-time.After(10 * time.Second):
		t.Fatal("the provider got no request")
	}

	relayed := relayConn(t, baseURL)
	run.exit(t, "0")
	require.NoError(t, <-done)
	assert.True(t, closedByRelay(relayed), "the relay ends with the attempt")
	assert.NoDirExists(t, home)
	assert.NotContains(t, run.stdout.String()+run.stderr.String(), connectionKey)
}

// A failed attempt of opencode names the connection and the reason of its
// latest request.
func TestOpenCodeConnectionFailure(t *testing.T) {
	t.Parallel()
	run := newOpenCodeRun(t, map[string]any{"provider": "opencode", "connection": "anthropic-main", "model": "gpt-5"}, "gpt-5-mini")
	env, done := run.start(t, run.ctx)
	assert.NotContains(t, run.file(t, "args"), "--variant", "no effort, no variant")

	resp := complete(t, parseOpenCodeContent(t, env["OPENCODE_CONFIG_CONTENT"]).Provider["dagu"].Options.BaseURL, env["MODEL_RELAY_API_KEY"], "gpt-5")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	run.exit(t, "1")
	require.ErrorContains(t, <-done, `connection "anthropic-main": model_not_allowed: model "gpt-5" is not in allowed_models`)
	assert.Contains(t, run.stderr.String(), "model request POST /chat/completions: model_not_allowed")
	assert.Empty(t, run.keys, "the provider got no request")
}

// The provider dagu speaks the protocol that the connection serves for
// opencode through the AI SDK package of that protocol, at the path that
// the relay serves its operations under. A model without a variant
// declares nothing, so opencode keeps its defaults.
func TestOpenCodeConfig(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]struct{ npm, baseURL string }{
		connection.ProtocolAnthropicMessages: {npm: "@ai-sdk/anthropic", baseURL: "http://127.0.0.1:4242/v1"},
		connection.ProtocolOpenAIChat:        {npm: "@ai-sdk/openai-compatible", baseURL: "http://127.0.0.1:4242"},
	}
	for protocol, want := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			env := openCodeConfig(protocol, "http://127.0.0.1:4242", map[string]any{"model": "dagu/claude-sonnet-4-6"})
			require.Len(t, env, 1)
			content, ok := strings.CutPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
			require.True(t, ok, env[0])
			dagu := parseOpenCodeContent(t, content).Provider["dagu"]
			assert.Equal(t, want.npm, dagu.NPM)
			assert.Equal(t, want.baseURL, dagu.Options.BaseURL)
			assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {}}, dagu.Models)
		})
	}
}

// The environment of the deployment can hold a route, a credential, a
// config, and the homes of opencode in any letter case. The step drops
// them.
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
		"Xdg_Config_Home=/home/user/.config",
		"XDG_DATA_HOME=/home/user/.local/share",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"OPENCODE_PERMISSION={}",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"XDG_CONFIG_HOME=/tmp/home",
		"XDG_DATA_HOME=/tmp/home",
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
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
		assert.Equal(t, map[string]map[string]any{model: {}}, parseOpenCodeContent(t, content).Provider["dagu"].Models)
	}
}
