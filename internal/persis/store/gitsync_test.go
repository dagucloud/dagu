// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

func TestGitSyncStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := store.NewGitSyncStore(file.NewCollection(dir), newTestEncryptor(t))

	got, err := s.Get(t.Context())
	require.NoError(t, err)
	assert.Nil(t, got, "nothing stored yet")

	want := &gitsync.Config{
		Enabled:     true,
		Repository:  "github.com/acme/dags",
		Branch:      "main",
		Path:        "teams/ops",
		PushEnabled: true,
		Auth: gitsync.AuthConfig{
			Type:          gitsync.AuthTypeSSH,
			Token:         "token-plain-value",
			SSHKey:        "ssh-key-plain-value",
			SSHPassphrase: "passphrase-plain-value",
		},
		AutoSync: gitsync.AutoSyncConfig{Enabled: true, OnStartup: true, Interval: 300},
		Commit:   gitsync.CommitConfig{AuthorName: "Ops", AuthorEmail: "ops@example.com"},
	}
	require.NoError(t, s.Save(t.Context(), want))

	got, err = s.Get(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// The credentials are never on disk in plain text.
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		data, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, secret := range []string{"token-plain-value", "ssh-key-plain-value", "passphrase-plain-value"} {
			assert.False(t, strings.Contains(string(data), secret), "%s holds %s", f, secret)
		}
	}
}

// Settings whose credentials another key encrypted still name their
// repository and path.
func TestGitSyncStoreOtherKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	saved := &gitsync.Config{
		Enabled: true, Repository: "github.com/acme/dags", Branch: "main", Path: "ops",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "secret"},
	}
	require.NoError(t, store.NewGitSyncStore(file.NewCollection(dir), newTestEncryptor(t)).Save(t.Context(), saved))

	other, err := crypto.NewEncryptor("another-key")
	require.NoError(t, err)
	got, err := store.NewGitSyncStore(file.NewCollection(dir), other).Get(t.Context())
	require.Error(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "github.com/acme/dags", got.Repository)
	assert.Equal(t, "ops", got.Path)
	assert.Empty(t, got.Auth.Token)
}

// Without the key, settings without credentials still save, and stored
// credentials, which cannot be read, are kept: no save replaces them.
func TestGitSyncStoreWithoutKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := store.NewGitSyncStore(file.NewCollection(dir), nil)
	err := s.Save(t.Context(), &gitsync.Config{Enabled: true, Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "t"}})
	require.Error(t, err)
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: "github.com/acme/dags"}))

	keyed := store.NewGitSyncStore(file.NewCollection(dir), newTestEncryptor(t))
	require.NoError(t, keyed.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: "github.com/acme/dags",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "secret"},
	}))
	require.Error(t, s.Save(t.Context(), &gitsync.Config{Repository: "github.com/acme/dags", Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken}}))
	got, err := keyed.Get(t.Context())
	require.NoError(t, err)
	assert.True(t, got.Enabled)
	assert.Equal(t, "secret", got.Auth.Token)
}

// A repository URL that carries credentials is refused, since the URL is
// stored in plain text.
func TestGitSyncStoreRefusesURLCredentials(t *testing.T) {
	t.Parallel()
	s := store.NewGitSyncStore(file.NewCollection(t.TempDir()), newTestEncryptor(t))
	for _, repo := range []string{"https://user:secret@github.com/acme/dags.git", "https://token@github.com/acme/dags.git", "user:secret@github.com/acme/dags", "https://user:%zz@github.com/acme/dags", "x:dummy@github.com/acme/dags", "ssh://git:secret@github.com/acme/dags.git", "ssh://git:sec/ret@github.com/acme/dags.git", "secret@git.example.com:8443/acme/dags", "secret@git.example.com:/acme/dags"} {
		err := s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: repo})
		var validation *gitsync.ValidationError
		require.ErrorAs(t, err, &validation, repo)
		require.NotContains(t, err.Error(), "secret", "the error never repeats the URL")
	}
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: "git@github.com:acme/dags.git"}))
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: "ssh://git@github.com/acme/dags.git"}))
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: "deploy@git.example.com:acme/dags.git"}))
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: "file:///srv/git/dags.git"}))
	require.NoError(t, s.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: `C:\repos\dags`}), "a local path is no URL")
}
