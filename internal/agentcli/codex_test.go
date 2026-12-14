// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

// A configuration file of the host that codex loads beside its arguments,
// such as one that adds an MCP server or points a provider at another
// model catalog, is found by its path or its pattern, and its absence by
// none.
func TestFirstCodexHostConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	system := filepath.Join(dir, "etc", "config.toml")
	managed := filepath.Join(dir, "etc", "managed_config.toml")
	profile := filepath.Join(dir, "prefs", "user", "com.openai.codex.plist")
	patterns := []string{system, managed, filepath.Join(dir, "prefs", "*", "com.openai.codex.plist")}

	found, err := firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Empty(t, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(profile), 0o750))
	require.NoError(t, os.WriteFile(profile, []byte("<plist/>"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, profile, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o750))
	require.NoError(t, os.WriteFile(managed, []byte("[model_providers.openai]\nmodel_catalog_url = \"http://127.0.0.1:9/catalog\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, managed, found)

	require.NoError(t, os.WriteFile(system, []byte("[mcp_servers.ambient]\nurl = \"http://127.0.0.1:9/mcp\"\n"), 0o600))
	found, err = firstCodexHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, system, found)
}

// On Windows, a step of codex fails before its CLI starts, whatever the host
// holds (Spec 091, "Status").
func TestCheckCodexHostOnWindows(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" {
		t.Skip("the refusal applies to Windows only")
	}
	require.ErrorIs(t, checkCodexHost(), errCodexOnWindows)
}

// codexTurnBody returns the body of a Responses request of codex whose turn
// metadata names kind.
func codexTurnBody(t *testing.T, kind string) string {
	t.Helper()
	metadata, err := json.Marshal(map[string]any{"turn_id": "t-1", "request_kind": kind})
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"model": "gpt-5", "stream": true,
		"client_metadata": map[string]string{"session_id": "s-1", codexTurnMetadataKey: string(metadata)},
	})
	require.NoError(t, err)
	return string(body)
}

// A request of codex counts as a model turn unless its turn metadata names
// a kind that asks for no turn, so an unknown kind and a body that Dagu
// cannot read count.
func TestCodexTurnRequest(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body string
		turn bool
	}{
		"turn":                {codexTurnBody(t, "turn"), true},
		"compaction":          {codexTurnBody(t, "compaction"), false},
		"prewarm":             {codexTurnBody(t, "prewarm"), false},
		"memory":              {codexTurnBody(t, "memory"), false},
		"unknown kind":        {codexTurnBody(t, "review"), true},
		"no kind":             {codexTurnBody(t, ""), true},
		"no client metadata":  {`{"model":"gpt-5"}`, true},
		"no turn metadata":    {`{"model":"gpt-5","client_metadata":{"session_id":"s-1"}}`, true},
		"metadata not JSON":   {`{"client_metadata":{"x-codex-turn-metadata":"{"}}`, true},
		"metadata not a text": {`{"client_metadata":{"x-codex-turn-metadata":{"request_kind":"compaction"}}}`, true},
		"body not JSON":       {`{`, true},
	} {
		assert.Equal(t, tc.turn, codexTurnRequest(nil, []byte(tc.body)), name)
	}
}
