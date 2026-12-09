// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// newPiRun is newClaudeRun for the fake pi.
func newPiRun(t *testing.T, config map[string]any, allowedModels ...string) *cliRun {
	t.Helper()
	run, err := setUpCLI(t, "pi", config, allowedModels)
	require.NoError(t, err)
	return run
}

// piProviders is the part of models.json that the adapter writes.
type piProviders struct {
	Providers map[string]struct {
		BaseURL string           `json:"baseUrl"`
		API     string           `json:"api"`
		APIKey  string           `json:"apiKey"`
		Models  []map[string]any `json:"models"`
	} `json:"providers"`
}

func parsePiModels(t *testing.T, content []byte) piProviders {
	t.Helper()
	var parsed piProviders
	require.NoError(t, json.Unmarshal(content, &parsed), string(content))
	return parsed
}

// An attempt of pi on a model connection selects the provider dagu of the
// models.json of a PI_CODING_AGENT_DIR of its own, which holds nothing
// else, and keeps its sessions in another empty folder of its own. dagu
// points at the relay of the attempt and reads the relay secret from a
// variable. The attempt gets the model of the DAG's llm block, its effort
// as the thinking level, no project-local files, and no connection or
// effort flag. A request with the relay secret reaches the provider with
// the connection's key, and the relay and the folders end with the attempt
// (Spec 093 "Adapters").
func TestPiConnection(t *testing.T) {
	t.Parallel()
	run := newPiRun(t, map[string]any{"provider": "pi", "connection": "anthropic-main", "effort": "high"})
	env, done := run.start(t, run.ctx)

	agentDir, secret := env["PI_CODING_AGENT_DIR"], env["MODEL_RELAY_API_KEY"]
	assert.NotEqual(t, "/home/user/.pi/agent", agentDir)
	assert.Equal(t, "models.json\n", run.file(t, "config"), "the folder holds no login and no settings")
	sessionDir := env["PI_CODING_AGENT_SESSION_DIR"]
	assert.NotEqual(t, "/home/user/.pi/sessions", sessionDir)
	assert.NotEqual(t, agentDir, sessionDir, "the CLI writes no file beside its models.json")
	assert.DirExists(t, sessionDir)
	modelsPath := filepath.Join(agentDir, "models.json")
	info, err := os.Stat(modelsPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	content, err := os.ReadFile(modelsPath) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	models := parsePiModels(t, content)
	require.Len(t, models.Providers, 1)
	dagu := models.Providers["dagu"]
	baseURL := dagu.BaseURL
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Equal(t, "openai-responses", dagu.API)
	assert.Equal(t, "$MODEL_RELAY_API_KEY", dagu.APIKey)
	assert.Equal(t, []map[string]any{{
		"id": "claude-sonnet-4-6", "reasoning": true, "thinkingLevelMap": map[string]any{"xhigh": "xhigh"},
	}}, dagu.Models, "pi applies a thinking level only to a model that reasons")
	args := run.file(t, "args")
	assert.Equal(t, "--provider\ndagu\n-p\nReview.\n--model\nclaude-sonnet-4-6\n--no-approve\n--thinking\nhigh\n", args)
	assert.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, args, secret)
	assert.NotContains(t, string(content), secret)
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	assert.NotContains(t, env, "Pi_Package_Dir")
	assert.Equal(t, "1", env["PI_OFFLINE"], "a setting of pi that changes no route or credential stays")
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])

	resp := respond(t, baseURL, secret, "claude-sonnet-4-6")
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
	assert.NoDirExists(t, agentDir)
	assert.NoDirExists(t, sessionDir)
	assert.NotContains(t, run.stdout.String()+run.stderr.String(), connectionKey)
}

// A failed attempt of pi names the connection and the reason of its latest
// request. Without effort, the model declares no reasoning, so pi keeps its
// default.
func TestPiConnectionFailure(t *testing.T) {
	t.Parallel()
	run := newPiRun(t, map[string]any{"provider": "pi", "connection": "anthropic-main", "model": "gpt-5"}, "gpt-5-mini")
	env, done := run.start(t, run.ctx)
	assert.NotContains(t, run.file(t, "args"), "--thinking", "no effort, no thinking level")
	content, err := os.ReadFile(filepath.Join(env["PI_CODING_AGENT_DIR"], "models.json"))
	require.NoError(t, err)
	dagu := parsePiModels(t, content).Providers["dagu"]
	assert.Equal(t, []map[string]any{{"id": "gpt-5"}}, dagu.Models)

	resp := respond(t, dagu.BaseURL, env["MODEL_RELAY_API_KEY"], "gpt-5")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	run.exit(t, "1")
	require.ErrorContains(t, <-done, `connection "anthropic-main": model_not_allowed: model "gpt-5" is not in allowed_models`)
	assert.Contains(t, run.stderr.String(), "model request POST /responses: model_not_allowed")
	assert.Empty(t, run.keys, "the provider got no request")
}

// The provider dagu speaks the protocol that the connection serves for pi
// through the API type of that protocol, at the relay's root, where the
// clients of pi add the paths of their operations. pi expands variables
// and runs commands in the key and the headers of models.json only, so a
// model ID that a run sets reaches the CLI as written.
func TestPiModels(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]string{
		connection.ProtocolAnthropicMessages: "anthropic-messages",
		connection.ProtocolOpenAIResponses:   "openai-responses",
		connection.ProtocolOpenAIChat:        "openai-completions",
	}
	for protocol, api := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			name, content := piModels(protocol, "http://127.0.0.1:4242", map[string]any{"model": "$HOME"})
			assert.Equal(t, "models.json", name)
			dagu := parsePiModels(t, content).Providers["dagu"]
			assert.Equal(t, api, dagu.API)
			assert.Equal(t, "http://127.0.0.1:4242", dagu.BaseURL)
			assert.Equal(t, []map[string]any{{"id": "$HOME"}}, dagu.Models)
		})
	}
}

// The environment of the deployment can name another agent folder of pi,
// directly or through its package folder, and another session folder, in
// any letter case. The step drops them.
func TestPiEnvironment(t *testing.T) {
	t.Parallel()
	env := piEnvironment([]string{
		"PATH=/usr/bin",
		"PI_CODING_AGENT_DIR=/home/user/.pi/agent",
		"pi_package_dir=/opt/pi",
		"Pi_Coding_Agent_Session_Dir=/home/user/.pi/sessions",
		"PI_OFFLINE=1",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/sessions")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"PI_OFFLINE=1",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"PI_CODING_AGENT_SESSION_DIR=/tmp/sessions",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}
