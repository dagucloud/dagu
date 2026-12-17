// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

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

// codexBaseURL is the base_url of the provider dagu in the config of codex.
var codexBaseURL = regexp.MustCompile(`base_url="([^"]*)"`)

// codexConfigOf returns the config.toml of the CODEX_HOME of env, which the
// attempt keeps while its CLI runs.
func codexConfigOf(t *testing.T, env map[string]string) string {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(env["CODEX_HOME"], "config.toml")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	return string(config)
}

// codexRelayOf returns the base_url of the provider dagu in the config of
// the CODEX_HOME of env.
func codexRelayOf(t *testing.T, env map[string]string) string {
	t.Helper()
	config := codexConfigOf(t, env)
	match := codexBaseURL.FindStringSubmatch(config)
	require.NotNil(t, match, config)
	return match[1]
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

// An attempt of codex on a model connection uses the provider dagu, which
// points at the relay of its attempt, reads the relay secret from a
// variable, and retries no request, in the config of a CODEX_HOME of its
// own that holds no login. It gets the model of the DAG's llm block, its
// effort as model_reasoning_effort, and no connection or effort flag. A
// Responses request with the relay secret reaches the provider with the
// connection's key, and the relay and the home end with the attempt (Spec
// 093 "Adapters").
func TestCodexConnection(t *testing.T) {
	t.Parallel()
	run := newCodexRun(t, map[string]any{"provider": "codex", "connection": "anthropic-main", "effort": "high"})
	env, done := run.start(t, run.ctx)

	args := run.file(t, "args")
	baseURL, secret := codexRelayOf(t, env), env["MODEL_RELAY_API_KEY"]
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Equal(t, "exec\nReview.\n--model\nclaude-sonnet-4-6\n--skip-git-repo-check\n", args)
	assert.Equal(t, `model_reasoning_effort="high"
model_provider="dagu"
model_providers.dagu={name="dagu",base_url="`+baseURL+`",env_key="MODEL_RELAY_API_KEY",wire_api="responses",request_max_retries=0,stream_max_retries=0}
`, codexConfigOf(t, env))
	assert.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, args, secret)
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "Openai_Org_Id"} {
		assert.NotContains(t, env, name)
	}
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])
	home := env["CODEX_HOME"]
	assert.NotEqual(t, "/home/user/.codex", home)
	assert.Equal(t, "config.toml\n", run.file(t, "config"), "CODEX_HOME holds no login and no other config")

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
func TestCodexConnectionFailure(t *testing.T) {
	t.Parallel()
	run := newCodexRun(t, map[string]any{"provider": "codex", "connection": "anthropic-main", "model": "gpt-5"})
	env, done := run.start(t, run.ctx)
	baseURL := codexRelayOf(t, env)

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
