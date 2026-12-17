// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	Policies  []openCodeRule `json:"policies"`
	Providers map[string]struct {
		Package  string `json:"package"`
		Settings struct {
			BaseURL string `json:"baseURL"`
			APIKey  string `json:"apiKey"`
		} `json:"settings"`
		Models map[string]map[string]any `json:"models"`
	} `json:"providers"`
	Permissions []openCodeRule `json:"permissions"`
	WebSearch   *bool          `json:"websearch"`
}

// openCodeRule is a rule of the policies or the permissions of a config of
// opencode.
type openCodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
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

// An attempt of opencode on a model connection runs the prompt itself with
// the provider dagu of OPENCODE_CONFIG_CONTENT as its only provider, which
// points at the relay of its attempt and reads the relay secret from a
// variable. Its homes are folders of its own that hold nothing, and it
// loads no project config, nothing of Claude Code, no skill and no web
// search. It gets the model of the DAG's llm block as a model of dagu with
// its effort after a "#", a session title, and no connection or effort
// flag. A request with the relay secret reaches the provider with the
// connection's key, and the relay and the folder end with the attempt
// (Spec 093 "Adapters").
func TestOpenCodeConnection(t *testing.T) {
	t.Parallel()
	run := newOpenCodeRun(t, map[string]any{"provider": "opencode", "connection": "anthropic-main", "effort": "high"})
	env, done := run.start(t, run.ctx)

	content := parseOpenCodeContent(t, env["OPENCODE_CONFIG_CONTENT"])
	assert.Equal(t, []openCodeRule{{"provider.use", "*", "deny"}, {"provider.use", "dagu", "allow"}}, content.Policies)
	dagu := content.Providers["dagu"]
	baseURL, secret := dagu.Settings.BaseURL, env["MODEL_RELAY_API_KEY"]
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Equal(t, "@opencode/ai/providers/openai-compatible", dagu.Package)
	assert.Equal(t, "{env:MODEL_RELAY_API_KEY}", dagu.Settings.APIKey)
	assert.Equal(t, map[string]map[string]any{"claude-sonnet-4-6": {"capabilities": map[string]any{
		"reasoning": map[string]any{"supported": true, "effort": []any{"high"}},
	}}}, dagu.Models, "opencode applies an effort only to a model that lists it")
	assert.Equal(t, []openCodeRule{{"skill", "*", "deny"}}, content.Permissions)
	require.NotNil(t, content.WebSearch)
	assert.False(t, *content.WebSearch)
	args := run.file(t, "args")
	assert.Equal(t, "run\nReview.\n--model\ndagu/claude-sonnet-4-6#high\n--standalone\n--title\ndagu\n", args)
	assert.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, args, secret)
	assert.NotContains(t, env["OPENCODE_CONFIG_CONTENT"], secret)
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	for _, name := range []string{"OPENCODE_API_KEY", "OPENCODE_AUTH_CONTENT", "OPENCODE_CONFIG_DIR", "OPENCODE_PERMISSION", "Opencode_Config_Content"} {
		assert.NotContains(t, env, name)
	}
	for _, name := range []string{"OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_DISABLE_CLAUDE_CODE", "OPENCODE_DISABLE_MODELS_FETCH"} {
		assert.Equal(t, "1", env[name], name)
	}
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])
	home := filepath.Dir(env["XDG_DATA_HOME"])
	homes := map[string]bool{}
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		assert.Equal(t, home, filepath.Dir(env[name]), "%s is a folder of the attempt", name)
		homes[env[name]] = true
	}
	assert.Len(t, homes, 4, "each home is a folder of its own")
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
	assert.Contains(t, run.file(t, "args"), "--model\ndagu/gpt-5\n", "no effort after the model")

	resp := complete(t, parseOpenCodeContent(t, env["OPENCODE_CONFIG_CONTENT"]).Providers["dagu"].Settings.BaseURL, env["MODEL_RELAY_API_KEY"], "gpt-5")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	run.exit(t, "1")
	require.ErrorContains(t, <-done, `connection "anthropic-main": model_not_allowed: model "gpt-5" is not in allowed_models`)
	assert.Contains(t, run.stderr.String(), "model request POST /chat/completions: model_not_allowed")
	assert.Empty(t, run.keys, "the provider got no request")
}
