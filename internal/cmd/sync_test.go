// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/goccy/go-yaml"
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

// A repository with both docs/ and wiki/ leaves the status without items, so
// the commands that select items from it report its error.
func TestSyncStatusError(t *testing.T) {
	t.Parallel()
	th, _ := setupSyncCommand(t, "docs/page.md", "wiki/page.md")
	const cause = `contains both "wiki" and legacy "docs" Wiki directories`
	require.ErrorContains(t, runSync(th, "pull"), cause)
	require.NoError(t, os.WriteFile(filepath.Join(th.Config.Paths.DAGsDir, "pending.yaml"), []byte("steps: []\n"), 0o600))

	for _, args := range [][]string{
		{"publish", "--all"},
		{"cleanup", "--dry-run"},
		{"delete", "--all-missing", "--dry-run"},
		{"mv", "pending", "moved", "--dry-run"},
	} {
		assert.ErrorContains(t, runSync(th, args...), cause, "sync %v", args)
	}
}

// An error that an earlier sync recorded does not stop a publish whose
// status lists the items.
func TestSyncPublishAll(t *testing.T) {
	t.Parallel()
	th, remote := setupSyncCommand(t, "synced.yaml")
	failPull := func() {
		require.NoError(t, fileutil.Rename(remote, remote+".away"))
		require.Error(t, runSync(th, "pull"))
		require.NoError(t, fileutil.Rename(remote+".away", remote))
		state, err := gitsync.NewStateManager(th.Config.Paths.DataDir).GetState()
		require.NoError(t, err)
		require.NotNil(t, state.LastError)
	}

	// No item is tracked before the first pull.
	failPull()
	require.NoError(t, runSync(th, "publish", "--all"))

	require.NoError(t, runSync(th, "pull"))
	require.NoError(t, runSync(th, "publish", "--all"))
	failPull()
	require.NoError(t, runSync(th, "publish", "--all"))

	require.NoError(t, os.WriteFile(filepath.Join(th.Config.Paths.DAGsDir, "pending.yaml"), []byte("steps: []\n"), 0o600))
	require.NoError(t, runSync(th, "publish", "--all"))
	repo, err := git.PlainOpen(remote)
	require.NoError(t, err)
	head, err := repo.Head()
	require.NoError(t, err)
	commit, err := repo.CommitObject(head.Hash())
	require.NoError(t, err)
	_, err = commit.File("pending.yaml")
	require.NoError(t, err)
}

// setupSyncCommand sets git_sync to a local bare repository that holds files,
// and returns the repository's path.
func setupSyncCommand(t *testing.T, files ...string) (test.Command, string) {
	t.Helper()
	th := test.SetupCommand(t)
	root := t.TempDir()

	source := filepath.Join(root, "source")
	repo, err := git.PlainInit(source, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(
		plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	worktree, err := repo.Worktree()
	require.NoError(t, err)
	for _, name := range files {
		path := filepath.Join(source, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("steps: []\n"), 0o600))
		_, err = worktree.Add(name)
		require.NoError(t, err)
	}
	_, err = worktree.Commit("initial", &git.CommitOptions{
		Author: &object.Signature{Name: "Test User", Email: "test@example.com", When: time.Now()},
	})
	require.NoError(t, err)
	remote := filepath.Join(root, "remote.git")
	_, err = git.PlainClone(remote, true, &git.CloneOptions{URL: source})
	require.NoError(t, err)

	configFile := th.Config.Paths.ConfigFileUsed
	data, err := fileutil.ReadFile(configFile)
	require.NoError(t, err)
	settings := map[string]any{}
	require.NoError(t, yaml.Unmarshal(data, &settings))
	settings["git_sync"] = map[string]any{
		"enabled": true, "repository": remote, "branch": "main", "push_enabled": true,
		// The file transport ignores the token that the config requires.
		"auth": map[string]any{"token": "unused"},
	}
	data, err = yaml.Marshal(settings)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configFile, data, 0o600))
	return th, remote
}

func runSync(th test.Command, args ...string) error {
	return th.ExecuteCommand(Sync(), test.CmdTest{Args: append([]string{"sync"}, args...)})
}
