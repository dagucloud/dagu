// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package profile_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/profile"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

func TestManagerCopy(t *testing.T) {
	ctx := context.Background()
	profileStore, secretStore := newProfileManagerStores(t)
	manager := profile.NewManager(profileStore, secretStore)
	now := managerTestNow()
	source, err := profile.New(profile.CreateInput{Name: "source", Protected: true}, now)
	require.NoError(t, err)
	require.NoError(t, source.SetStatus(profile.StatusDisabled, "alice", now))
	require.NoError(t, source.SetVariable("LOG_LEVEL", "debug", "alice", now))
	require.NoError(t, profileStore.Create(ctx, source))
	source, err = manager.SetSecret(ctx, source, "API_TOKEN", "original", "alice")
	require.NoError(t, err)

	target, err := profile.New(profile.CreateInput{Name: "copy", CreatedBy: "bob"}, now)
	require.NoError(t, err)
	require.NoError(t, manager.Copy(ctx, target, source))
	copied, err := profileStore.GetByName(ctx, "copy")
	require.NoError(t, err)
	assert.NotEqual(t, source.ID, copied.ID)
	assert.True(t, copied.Protected)
	assert.Equal(t, profile.StatusDisabled, copied.Status)
	require.Len(t, copied.Entries, 2)
	assert.Equal(t, "debug", copied.Entries[0].Value)
	assert.NotEqual(t, source.Entries[1].SecretID, copied.Entries[1].SecretID)
	copiedSecret, err := secretStore.GetByID(ctx, copied.Entries[1].SecretID)
	require.NoError(t, err)
	assert.Equal(t, "runtime-profile-copies/"+copied.ID+"/key-4150495f544f4b454e", copiedSecret.Ref)
	value, _, err := secretStore.ReadValue(ctx, copied.Entries[1].SecretID)
	require.NoError(t, err)
	assert.Equal(t, "original", value)
	_, err = manager.SetSecret(ctx, copied, "API_TOKEN", "rotated", "bob")
	require.NoError(t, err)
	value, _, err = secretStore.ReadValue(ctx, source.Entries[1].SecretID)
	require.NoError(t, err)
	assert.Equal(t, "original", value)

	duplicate, err := profile.New(profile.CreateInput{Name: "copy"}, now)
	require.NoError(t, err)
	require.ErrorIs(t, manager.Copy(ctx, duplicate, source), profile.ErrAlreadyExists)
	secrets, err := secretStore.List(ctx, secretpkg.ListOptions{})
	require.NoError(t, err)
	assert.Len(t, secrets, 2)
}

func TestManagerSetSecretCreatesManagedSecretAndProfileEntry(t *testing.T) {
	ctx := context.Background()
	profileStore, secretStore := newProfileManagerStores(t)
	manager := profile.NewManager(profileStore, secretStore)

	prof, err := profile.New(profile.CreateInput{Name: "local", CreatedBy: "alice"}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))

	updated, err := manager.SetSecret(ctx, prof, "API_TOKEN", "super-secret", "alice")
	require.NoError(t, err)

	require.Len(t, updated.Entries, 1)
	entry := updated.Entries[0]
	assert.Equal(t, "API_TOKEN", entry.Key)
	assert.Equal(t, profile.EntryKindSecret, entry.Kind)
	assert.NotEmpty(t, entry.SecretID)
	assert.Empty(t, entry.Value)

	sec, err := secretStore.GetByRef(ctx, "", profile.SecretRef("local", "API_TOKEN"))
	require.NoError(t, err)
	assert.Equal(t, entry.SecretID, sec.ID)

	value, version, err := secretStore.ResolveValue(ctx, entry.SecretID)
	require.NoError(t, err)
	assert.Equal(t, "super-secret", value)
	assert.Equal(t, 1, version.Version)
}

func TestManagerSetSecretDoesNotRotateWhenProfileUpdateFails(t *testing.T) {
	ctx := context.Background()
	profileStore, secretStore := newProfileManagerStores(t)

	prof, err := profile.New(profile.CreateInput{Name: "local", CreatedBy: "alice"}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))

	sec, err := secretpkg.New(secretpkg.CreateInput{
		Workspace:    "",
		Ref:          profile.SecretRef("local", "API_TOKEN"),
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "alice",
	}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{
		Value:     "old-value",
		CreatedBy: "alice",
	}))

	manager := profile.NewManager(failingProfileUpdateStore{
		Store: profileStore,
		err:   fmt.Errorf("forced profile update failure"),
	}, secretStore)

	_, err = manager.SetSecret(ctx, prof, "API_TOKEN", "new-value", "alice")
	require.Error(t, err)

	value, _, err := secretStore.ResolveValue(ctx, sec.ID)
	require.NoError(t, err)
	assert.Equal(t, "old-value", value)
}

func TestManagerEnsureRunnableRejectsDisabledProfiles(t *testing.T) {
	ctx := context.Background()
	profileStore, secretStore := newProfileManagerStores(t)
	manager := profile.NewManager(profileStore, secretStore)

	prof, err := profile.New(profile.CreateInput{Name: "local", CreatedBy: "alice"}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, prof.SetStatus(profile.StatusDisabled, "alice", managerTestNow()))
	require.NoError(t, profileStore.Create(ctx, prof))

	_, err = manager.EnsureRunnable(ctx, "local")
	assert.ErrorIs(t, err, profile.ErrDisabled)
}

// An entry whose secret holds another ref than the one its key gives, as
// after a migration that found the ref taken, rotates its own secret and
// leaves the secret at that ref alone.
func TestManagerSetSecretRotatesEntrySecret(t *testing.T) {
	ctx := context.Background()
	profileStore, secretStore := newProfileManagerStores(t)
	manager := profile.NewManager(profileStore, secretStore)
	prof, err := profile.New(profile.CreateInput{Name: "local"}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(ctx, prof))
	ref := profile.SecretRef("local", "API_TOKEN")
	other := createManagerSecret(t, secretStore, ref, "other")
	own := createManagerSecret(t, secretStore, ref+"-v2", "old")
	require.NoError(t, prof.SetSecret("API_TOKEN", own, "", managerTestNow()))
	require.NoError(t, profileStore.Update(ctx, prof))

	updated, err := manager.SetSecret(ctx, prof, "API_TOKEN", "new", "")
	require.NoError(t, err)

	assert.Equal(t, own, updated.Entries[0].SecretID)
	value, _, err := secretStore.ResolveValue(ctx, own)
	require.NoError(t, err)
	assert.Equal(t, "new", value)
	value, _, err = secretStore.ResolveValue(ctx, other)
	require.NoError(t, err)
	assert.Equal(t, "other", value)
}

func createManagerSecret(t *testing.T, store secretpkg.Store, ref, value string) string {
	t.Helper()
	sec, err := secretpkg.New(secretpkg.CreateInput{Ref: ref, ProviderType: secretpkg.ProviderDaguManaged}, managerTestNow())
	require.NoError(t, err)
	require.NoError(t, store.Create(context.Background(), sec, &secretpkg.WriteValueInput{Value: value}))
	return sec.ID
}

func newProfileManagerStores(t *testing.T) (profile.Store, secretpkg.Store) {
	t.Helper()

	backend := testutil.NewMemoryBackend()
	profileStore, err := persiststore.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	enc, err := crypto.NewEncryptor("test-key-for-profile-manager")
	require.NoError(t, err)
	secretStore, err := persiststore.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)

	return profileStore, secretStore
}

func managerTestNow() time.Time {
	return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
}

type failingProfileUpdateStore struct {
	profile.Store
	err error
}

func (s failingProfileUpdateStore) Update(context.Context, *profile.Profile) error {
	return s.err
}
