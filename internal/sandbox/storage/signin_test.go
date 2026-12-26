// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// defaultNamespace is the namespace that every host has.
var defaultNamespace = storage.Namespace{Name: "default"}

// A CLI has a sign-in for a namespace while its folder, which only the user
// of Dagu can open, holds each file of its credential as a regular file; a
// link, which a program of a sandbox can make, counts as none. Each
// namespace has its own. Sign-out deletes the folder, and says whether it
// held a sign-in, and the deletion of a namespace deletes all of its
// folders.
func TestSignIns(t *testing.T) {
	ctx := context.Background()
	host := storage.Host{Dir: t.TempDir()}
	ops := storage.Namespace{ID: "0b3a8e0e-6f0b-4c47-9d64-1f1f7c1a2b3c", Name: "ops"}
	signedIn := func(ns storage.Namespace) map[string]bool {
		t.Helper()
		list, err := storage.SignIns(host, ns)
		require.NoError(t, err)
		got := map[string]bool{}
		for _, in := range list {
			got[in.CLI] = in.SignedIn
		}
		return got
	}
	assert.Equal(t, map[string]bool{"claude": false, "codex": false}, signedIn(defaultNamespace))

	claude, err := storage.SignInDir(host, defaultNamespace, "claude")
	require.NoError(t, err)
	info, err := os.Stat(claude)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	credentials := filepath.Join(claude, ".credentials.json")
	require.NoError(t, os.Symlink("/etc/hosts", credentials))
	assert.False(t, signedIn(defaultNamespace)["claude"], "a link to the credential")
	require.NoError(t, os.Remove(credentials))
	require.NoError(t, os.WriteFile(credentials, []byte("{}"), 0o600))
	assert.Equal(t, map[string]bool{"claude": true, "codex": false}, signedIn(defaultNamespace))
	assert.False(t, signedIn(ops)["claude"], "another namespace")

	require.ErrorIs(t, storage.SignOut(ctx, host, defaultNamespace, "codex"), storage.ErrNotFound)
	require.NoError(t, storage.SignOut(ctx, host, defaultNamespace, "claude"))
	assert.NoDirExists(t, claude)
	codex, err := storage.SignInDir(host, defaultNamespace, "codex")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(codex, "auth.json.lock"), nil, 0o600))
	require.ErrorIs(t, storage.SignOut(ctx, host, defaultNamespace, "codex"), storage.ErrNotFound)
	assert.NoDirExists(t, codex, "sign-out deletes a folder without a sign-in too")
	_, err = storage.SignInDir(host, defaultNamespace, "gemini")
	require.ErrorIs(t, err, storage.ErrNoSignIn)
	require.ErrorIs(t, storage.SignOut(ctx, host, defaultNamespace, "goose"), storage.ErrNoSignIn)

	codex, err = storage.SignInDir(host, ops, "codex")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(codex, "auth.json"), []byte("{}"), 0o600))
	assert.True(t, signedIn(ops)["codex"])
	require.NoError(t, storage.DeleteSignIns(ctx, host, ops))
	assert.NoDirExists(t, filepath.Join(host.Dir, "sign-ins", ops.ID))
	require.NoError(t, storage.DeleteSignIns(ctx, host, ops), "a namespace without sign-ins")
}

// A pending sign-in starts in an empty folder of its own. Its end puts the
// credential that the CLI wrote there in place of the sign-in of the
// namespace, and nothing else of what the CLI wrote, such as the lock and
// the logs of codex. A sign-in that wrote none, or a link, leaves that
// sign-in as it was. A sign-out meanwhile leaves it nothing to keep. Each
// end deletes the folder.
func TestPendingSignIn(t *testing.T) {
	host := storage.Host{Dir: t.TempDir()}
	start := func() *storage.PendingSignIn {
		t.Helper()
		pending, err := storage.StartSignIn(host, defaultNamespace, "codex")
		require.NoError(t, err)
		entries, err := os.ReadDir(pending.Dir)
		require.NoError(t, err)
		require.Empty(t, entries)
		return pending
	}
	write := func(pending *storage.PendingSignIn, credential string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(pending.Dir, "auth.json"), []byte(credential), 0o600))
	}
	end := func(pending *storage.PendingSignIn) bool {
		t.Helper()
		signedIn, err := pending.End()
		require.NoError(t, err)
		assert.NoDirExists(t, pending.Dir)
		return signedIn
	}
	dir := filepath.Join(host.Dir, "sign-ins", "default", "codex")
	credential := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "auth.json"))
		require.NoError(t, err)
		return string(data)
	}

	first := start()
	write(first, "first")
	require.NoError(t, os.WriteFile(filepath.Join(first.Dir, "auth.json.lock"), nil, 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(first.Dir, "log"), 0o700))
	assert.True(t, end(first))
	assert.Equal(t, "first", credential())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "auth.json", entries[0].Name())

	assert.False(t, end(start()), "a sign-in cut off before the CLI wrote")
	link := start()
	require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(link.Dir, "auth.json")))
	assert.False(t, end(link), "a link")
	assert.Equal(t, "first", credential())

	again := start()
	write(again, "again")
	assert.True(t, end(again))
	assert.Equal(t, "again", credential())

	signedOut := start()
	write(signedOut, "signed out")
	require.NoError(t, storage.SignOut(context.Background(), host, defaultNamespace, "codex"))
	assert.False(t, end(signedOut))
	assert.NoDirExists(t, dir)

	_, err = storage.StartSignIn(host, defaultNamespace, "gemini")
	require.ErrorIs(t, err, storage.ErrNoSignIn)
}
