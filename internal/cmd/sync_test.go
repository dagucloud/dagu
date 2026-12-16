// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sync commands run the default project's git sync with the settings
// set in the UI, unless config.yaml sets them, with projects on or off.
func TestGitSyncSettings(t *testing.T) {
	t.Parallel()
	for _, projects := range []bool{true, false} {
		t.Run(fmt.Sprintf("projects=%t", projects), func(t *testing.T) {
			t.Parallel()
			checkGitSyncSettings(t, projects)
		})
	}
}

func checkGitSyncSettings(t *testing.T, projects bool) {
	cfg := runtimeStoresConfig(t)
	cfg.ProjectsEnabled = projects
	server := file.NewServerStores(cfg)
	settings, err := file.NewProjectSettings(cfg, server, project.DefaultName)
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
