// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newCodexRun is newClaudeRun for the fake codex.
func newCodexRun(t *testing.T, config map[string]any, allowedModels ...string) *cliRun {
	t.Helper()
	run, err := setUpCLI(t, "codex", config, allowedModels)
	require.NoError(t, err)
	return run
}

// codexHomeConfig returns the config.toml of the CODEX_HOME of env, the
// environment of codex.
func codexHomeConfig(t *testing.T, env map[string]string) map[string]any {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(env["CODEX_HOME"], "config.toml"))
	require.NoError(t, err)
	var config map[string]any
	require.NoError(t, toml.Unmarshal(content, &config), string(content))
	return config
}

// codexRelayURL returns the base_url of the provider dagu of config.
func codexRelayURL(t *testing.T, config map[string]any) string {
	t.Helper()
	providers, _ := config["model_providers"].(map[string]any)
	dagu, _ := providers["dagu"].(map[string]any)
	baseURL, _ := dagu["base_url"].(string)
	require.NotEmpty(t, baseURL, config)
	return baseURL
}

// respond sends a Responses request to the relay at baseURL as codex
// would, with the relay secret as its bearer key.
func respond(t *testing.T, baseURL, secret, model string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/responses", strings.NewReader(`{"model":"`+model+`","stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	return resp
}

// An attempt of codex on a model connection uses the provider dagu of the
// config.toml of a CODEX_HOME of its own, which holds nothing else. dagu
// points at the relay of its attempt and reads the relay secret from a
// variable. The attempt gets the model of the DAG's llm block, its effort
// as model_reasoning_effort, and no connection, effort, or config flag. A
// Responses request with the relay secret reaches the provider with the
// connection's key, and the relay and the home end with the attempt
// (Spec 093 "Adapters").
func TestCodexConnection(t *testing.T) {
	t.Parallel()
	run := newCodexRun(t, map[string]any{"provider": "codex", "connection": "anthropic-main", "effort": "high"})
	env, done := run.start(t, run.ctx)

	home, secret := env["CODEX_HOME"], env["MODEL_RELAY_API_KEY"]
	assert.NotEqual(t, "/home/user/.codex", home)
	assert.Equal(t, "config.toml\n", run.file(t, "config"), "CODEX_HOME holds no login and no other config")
	config := codexHomeConfig(t, env)
	baseURL := codexRelayURL(t, config)
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Equal(t, map[string]any{
		"model_reasoning_effort": "high",
		"model_provider":         "dagu",
		"model_providers": map[string]any{"dagu": map[string]any{
			"name": "dagu", "base_url": baseURL, "env_key": "MODEL_RELAY_API_KEY", "wire_api": "responses",
		}},
	}, config)
	args := run.file(t, "args")
	assert.Equal(t, "exec\nReview.\n--model\nclaude-sonnet-4-6\n--skip-git-repo-check\n", args)
	assert.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, args, secret)
	content, err := os.ReadFile(filepath.Join(home, "config.toml"))
	require.NoError(t, err)
	assert.NotContains(t, string(content), secret)
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "Openai_Org_Id"} {
		assert.NotContains(t, env, name)
	}
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])

	resp := respond(t, baseURL, secret, "claude-sonnet-4-6")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "done")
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

// A failed attempt of codex names the connection and the reason of its
// latest request: a background response is refused before the provider.
// Without effort, the config sets no model_reasoning_effort.
func TestCodexConnectionFailure(t *testing.T) {
	t.Parallel()
	run := newCodexRun(t, map[string]any{"provider": "codex", "connection": "anthropic-main", "model": "gpt-5"})
	env, done := run.start(t, run.ctx)
	config := codexHomeConfig(t, env)
	assert.NotContains(t, config, "model_reasoning_effort")
	baseURL := codexRelayURL(t, config)

	req, err := http.NewRequest(http.MethodPost, baseURL+"/responses", strings.NewReader(`{"model":"gpt-5","background":true}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+env["MODEL_RELAY_API_KEY"])
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	run.exit(t, "1")
	require.ErrorContains(t, <-done, `connection "anthropic-main": request_not_allowed: a background response`)
	assert.Contains(t, run.stderr.String(), "model request POST /responses: request_not_allowed")
	assert.Empty(t, run.keys, "the provider got no request")
}

// The values of config.toml reach codex as written, whatever TOML quotes
// they hold.
func TestCodexConfigTOML(t *testing.T) {
	t.Parallel()
	baseURL, effort := `http://127.0.0.1:4242/a"b'c\d`, "high\"\n"
	name, content := codexConfigTOML("", baseURL, map[string]any{"effort": effort})
	assert.Equal(t, "config.toml", name)
	var config map[string]any
	require.NoError(t, toml.Unmarshal(content, &config), string(content))
	assert.Equal(t, effort, config["model_reasoning_effort"])
	assert.Equal(t, baseURL, codexRelayURL(t, config))
}

// The environment of the deployment can hold a route and a credential of
// codex in any letter case. The step drops them.
func TestCodexEnvironment(t *testing.T) {
	t.Parallel()
	env := codexEnvironment([]string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=key",
		"OPENAI_BASE_URL=http://egress-proxy:8080",
		"CODEX_API_KEY=key",
		"CODEX_HOME=/home/user/.codex",
		"openai_api_key=key",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CODEX_HOME=/tmp/home",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}
