// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSortProfileEnv(t *testing.T) {
	secrets := []string{"token-secret-1", "peer-token-2", "store-key-3", "url-token-4", "url-token-5"}
	environ := []string{
		"PATH=/usr/bin",
		"DAGU_TZ=Asia/Tokyo",
		"DAGU_HOME=home",
		"DAGU_DAGS_DIR=dags",
		"DAGU__DATA=legacy-data",
		"DAGU_LOG_DIR=",
		"DAGU_PUBLIC_URL=https://dagu.example.com:8443/path",
		"DAGU_AUTH_TOKEN_SECRET=" + secrets[0],
		"DAGU_PEER.TOKEN=" + secrets[1],
		"DAGU_ENCRYPTION_KEY=" + secrets[2],
		"DAGU_SECRETS_VAULT_ADDRESS=https://dagu:" + secrets[3] + "@vault.example.com",
		"DAGU_GITSYNC_REPOSITORY=https://alice@example.com:" + secrets[4] + "@git.example.com/repo.git",
		"DAGU_CERT_FILE=certs/server.pem",
		"DAGU_OPENCODE_EXECUTABLE=bin/opencode",
		"DAGU_BROWSER_SLOTS_DIR= ",
		"DAGU_WORKER_COORDINATORS=coordinator.example.com:50055",
		"DAGU_EXPERIMENT=on",
		"DAGU_MCP_API_KEY=key",
	}

	env := SortProfileEnv(environ)

	abs := func(path string) string {
		t.Helper()
		resolved, err := filepath.Abs(path)
		require.NoError(t, err)
		return resolved
	}
	assert.Equal(t, map[string]string{
		"DAGU_TZ":                  "Asia/Tokyo",
		"DAGU_HOME":                abs("home"),
		"DAGU_DAGS_DIR":            abs("dags"),
		"DAGU__DATA":               abs("legacy-data"),
		"DAGU_LOG_DIR":             "",
		"DAGU_PUBLIC_URL":          "https://dagu.example.com:8443/path",
		"DAGU_CERT_FILE":           abs(filepath.Join("certs", "server.pem")),
		"DAGU_OPENCODE_EXECUTABLE": abs(filepath.Join("bin", "opencode")),
		"DAGU_BROWSER_SLOTS_DIR":   " ",
		"DAGU_WORKER_COORDINATORS": "coordinator.example.com:50055",
	}, env.Kept)
	assert.Equal(t, []string{
		"DAGU_AUTH_TOKEN_SECRET",
		"DAGU_ENCRYPTION_KEY",
		"DAGU_GITSYNC_REPOSITORY",
		"DAGU_PEER.TOKEN",
		"DAGU_SECRETS_VAULT_ADDRESS",
	}, env.Credentials)
	assert.Equal(t, []string{"DAGU_EXPERIMENT", "DAGU_MCP_API_KEY"}, env.Unsupported)
	for _, value := range env.Kept {
		for _, secret := range secrets {
			assert.False(t, strings.Contains(value, secret), "kept value %q holds a credential", value)
		}
	}
}

// TestSortProfileEnvEmpty shows that an environment without DAGU_* variables
// gives empty lists, which a report prints as [] rather than null.
func TestSortProfileEnvEmpty(t *testing.T) {
	env := SortProfileEnv([]string{"PATH=/usr/bin"})

	assert.Empty(t, env.Kept)
	assert.NotNil(t, env.Credentials)
	assert.NotNil(t, env.Unsupported)
}

// TestSortProfileEnvCommand shows that a command name, which PATH finds,
// stays as it is.
func TestSortProfileEnvCommand(t *testing.T) {
	env := SortProfileEnv([]string{"DAGU_OPENCODE_EXECUTABLE=opencode"})

	assert.Equal(t, map[string]string{"DAGU_OPENCODE_EXECUTABLE": "opencode"}, env.Kept)
}
