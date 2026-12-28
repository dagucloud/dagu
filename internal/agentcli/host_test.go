// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A configuration file of the host that a CLI loads beside its arguments,
// such as one of codex that adds an MCP server or points a provider at
// another model catalog, is found by its path or its pattern, and its
// absence by none.
func TestFirstHostConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	system := filepath.Join(dir, "etc", "config.toml")
	managed := filepath.Join(dir, "etc", "managed_config.toml")
	profile := filepath.Join(dir, "prefs", "user", "com.openai.codex.plist")
	patterns := []string{system, managed, filepath.Join(dir, "prefs", "*", "com.openai.codex.plist")}

	found, err := firstHostConfig(patterns)
	require.NoError(t, err)
	assert.Empty(t, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(profile), 0o750))
	require.NoError(t, os.WriteFile(profile, []byte("<plist/>"), 0o600))
	found, err = firstHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, profile, found)

	require.NoError(t, os.MkdirAll(filepath.Dir(managed), 0o750))
	require.NoError(t, os.WriteFile(managed, []byte("[model_providers.openai]\nmodel_catalog_url = \"http://127.0.0.1:9/catalog\"\n"), 0o600))
	found, err = firstHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, managed, found)

	require.NoError(t, os.WriteFile(system, []byte("[mcp_servers.ambient]\nurl = \"http://127.0.0.1:9/mcp\"\n"), 0o600))
	found, err = firstHostConfig(patterns)
	require.NoError(t, err)
	assert.Equal(t, system, found)
}
