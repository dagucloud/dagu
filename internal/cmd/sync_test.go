// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sync commands run the default namespace's git sync with the settings
// set in the UI, unless config.yaml sets them, with namespaces on or off.
func TestGitSyncSettings(t *testing.T) {
	t.Parallel()
	for _, namespaces := range []bool{true, false} {
		t.Run(fmt.Sprintf("namespaces=%t", namespaces), func(t *testing.T) {
			t.Parallel()
			checkGitSyncSettings(t, namespaces)
		})
	}
}

func checkGitSyncSettings(t *testing.T, namespaces bool) {
	cfg := runtimeStoresConfig(t)
	cfg.NamespacesEnabled = namespaces
	server := file.NewServerStores(cfg)
	settings, err := file.NewNamespaceSettings(cfg, server, namespace.DefaultName)
	require.NoError(t, err)
	store, err := settings.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: "https://example.com/acme/dags.git", Branch: "main",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "secret"},
	}))
	ctx := &Context{Context: t.Context(), Config: cfg, serverStores: server}

	stored, err := gitSyncSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/acme/dags.git", stored.Repository)
	assert.Equal(t, "secret", stored.Auth.Token)
	assert.False(t, stored.FromConfigFile)

	cfg.GitSync = config.GitSyncConfig{Enabled: true, Repository: "https://example.com/acme/other.git", Branch: "main"}
	fromConfig, err := gitSyncSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/acme/other.git", fromConfig.Repository)
	assert.True(t, fromConfig.FromConfigFile)
}

// Settings whose credentials do not decrypt with the server's key, as after
// the key changed, still read without them, as on the server.
func TestGitSyncSettingsUndecryptable(t *testing.T) {
	t.Parallel()
	cfg := runtimeStoresConfig(t)
	settings, err := file.NewNamespaceSettings(cfg, file.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	store, err := settings.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: "https://example.com/acme/dags.git", Branch: "main",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "secret"},
	}))
	otherKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, os.WriteFile(crypto.KeyFile(cfg.Paths.DataDir), []byte(otherKey), 0o600))

	ctx := &Context{Context: t.Context(), Config: cfg, serverStores: file.NewServerStores(cfg)}
	stored, err := gitSyncSettings(ctx)
	require.NoError(t, err)
	assert.True(t, stored.Enabled)
	assert.Empty(t, stored.Auth.Token)
}

// A sync through a GitHub connection is refused while connections are off,
// as the server refuses it.
func TestSyncConnectionsOff(t *testing.T) {
	t.Parallel()
	cfg := runtimeStoresConfig(t)
	settings, err := file.NewNamespaceSettings(cfg, file.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	store, err := settings.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: "https://github.com/acme/dags.git", Branch: "main",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeConnection, Connection: "github-acme"},
	}))

	ctx := &Context{Context: t.Context(), Config: cfg, serverStores: file.NewServerStores(cfg), namespace: defaultNamespace()}
	_, err = newSyncService(ctx)
	require.ErrorIs(t, err, connection.ErrDisabled)
}

// The dry runs of cleanup and delete --all-missing list what the server
// takes, which leaves deletions in conflict.
func TestSettledMissingItems(t *testing.T) {
	t.Parallel()

	items := map[string]*gitsync.SyncItemState{
		"b":        {Status: gitsync.StatusMissing, PreviousStatus: string(gitsync.StatusSynced)},
		"a":        {Status: gitsync.StatusMissing, PreviousStatus: string(gitsync.StatusModified)},
		"conflict": {Status: gitsync.StatusMissing, PreviousStatus: string(gitsync.StatusConflict)},
		"synced":   {Status: gitsync.StatusSynced},
	}

	assert.Equal(t, []string{"a", "b"}, settledMissingItems(items))
}
