// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

func newConfiguredKey(t *testing.T) string {
	t.Helper()
	parts, err := generateAPIKey(4)
	require.NoError(t, err)
	return parts.fullKey
}

func configuredEntry(name, key string) ConfiguredServiceAccount {
	return ConfiguredServiceAccount{
		Name:            name,
		Role:            auth.RoleOperator,
		AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceA2A},
		Key:             key,
	}
}

func applyConfigured(data *keyData, svc *Service, entries ...ConfiguredServiceAccount) error {
	return svc.ApplyConfiguredServiceAccounts(context.Background(), data.backend.Lock(persis.CollectionAPIKeys), entries)
}

// Across starts, an account follows its entry: it is created with its key,
// takes a changed entry and a new key while staying disabled, and goes with
// its entry.
func TestApplyConfiguredServiceAccountsFollowsConfiguration(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	firstKey, secondKey := newConfiguredKey(t), newConfiguredKey(t)

	require.NoError(t, applyConfigured(data, data.start(t), configuredEntry("orqlet", firstKey)))
	svc := data.start(t)
	got, err := svc.ValidateAPIKey(ctx, firstKey)
	require.NoError(t, err)
	assert.Equal(t, "orqlet", got.Name)
	assert.Equal(t, auth.RoleOperator, got.Role)
	assert.Equal(t, []auth.APIKeySurface{auth.APIKeySurfaceA2A}, got.AllowedSurfaces)
	for _, collection := range []string{persis.CollectionAPIKeys, persis.CollectionServiceAccounts} {
		for _, record := range data.records(t, collection) {
			assert.NotContains(t, record, firstKey)
		}
	}
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	account := accounts[0].Account
	assert.Equal(t, auth.ServiceAccountManagedByConfig, account.ManagedBy)
	disabled := true
	_, err = svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Disabled: &disabled})
	require.NoError(t, err)

	changed := configuredEntry("Orqlet", secondKey)
	changed.Description = "Orqlet A2A client"
	changed.Role = auth.RoleViewer
	changed.AllowedSurfaces = []auth.APIKeySurface{auth.APIKeySurfaceMCP, auth.APIKeySurfaceREST}
	require.NoError(t, applyConfigured(data, data.start(t), changed))
	svc = data.start(t)
	accounts, err = svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, account.ID, accounts[0].Account.ID, "a changed entry keeps its account")
	assert.Equal(t, "Orqlet", accounts[0].Account.Name)
	assert.Equal(t, "Orqlet A2A client", accounts[0].Account.Description)
	assert.True(t, accounts[0].Account.Disabled, "the configuration leaves the account disabled")
	require.Len(t, accounts[0].Keys, 1)
	enabled := false
	_, err = svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Disabled: &enabled})
	require.NoError(t, err)
	_, err = svc.ValidateAPIKey(ctx, firstKey)
	require.ErrorIs(t, err, ErrInvalidAPIKey)
	got, err = svc.ValidateAPIKey(ctx, secondKey)
	require.NoError(t, err)
	assert.Equal(t, "Orqlet", got.Name)
	assert.Equal(t, auth.RoleViewer, got.Role)
	assert.ElementsMatch(t, changed.AllowedSurfaces, got.AllowedSurfaces)

	require.NoError(t, applyConfigured(data, data.start(t)))
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
}

// The UI and API can only disable and enable a managed account; every other
// change to it or to its key is refused.
func TestManagedServiceAccountRefusesChanges(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	require.NoError(t, applyConfigured(data, svc, configuredEntry("orqlet", newConfiguredKey(t))))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	account, key := accounts[0].Account, accounts[0].Keys[0]
	assert.Equal(t, auth.ServiceAccountManagedByConfig, key.ServiceAccountManagedBy)

	name, role := "renamed", auth.RoleAdmin
	_, err = svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Name: &name})
	require.ErrorIs(t, err, auth.ErrServiceAccountManaged)
	_, err = svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Role: &role})
	require.ErrorIs(t, err, auth.ErrServiceAccountManaged)
	require.ErrorIs(t, svc.DeleteServiceAccount(ctx, account.ID), auth.ErrServiceAccountManaged)
	_, err = svc.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name: "extra", AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST},
	}, "admin")
	require.ErrorIs(t, err, auth.ErrServiceAccountManaged)
	_, err = svc.UpdateAPIKey(ctx, key.ID, UpdateAPIKeyInput{Name: &name})
	require.ErrorIs(t, err, auth.ErrServiceAccountManaged)
	require.ErrorIs(t, svc.DeleteAPIKey(ctx, key.ID), auth.ErrServiceAccountManaged)

	disabled := true
	updated, err := svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Name: &account.Name, Disabled: &disabled})
	require.NoError(t, err, "disabling is allowed, also with the current name resent")
	assert.True(t, updated.Disabled)
}

// An entry never takes over what the configuration does not manage: an
// account with its name, ignoring case, a stored key with its value, also one
// without a digest, or a key with its name.
func TestApplyConfiguredServiceAccountsRefusesConflicts(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	account, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: "holder", Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess(),
	}, "admin")
	require.NoError(t, err)
	issued, err := svc.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name: "taken", AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST},
	}, "admin")
	require.NoError(t, err)
	legacyKey := newConfiguredKey(t)
	parts, err := hashAPIKey(legacyKey, 4)
	require.NoError(t, err)
	legacy, err := json.Marshal(auth.APIKeyForStorage{
		ID: "legacy", Name: "legacy", Role: auth.RoleViewer, KeyHash: parts.keyHash, KeyPrefix: parts.keyPrefix,
	})
	require.NoError(t, err)
	require.NoError(t, data.backend.Collection(persis.CollectionAPIKeys).Create(ctx, &persis.Record{ID: "legacy", Data: legacy}))
	before := data.records(t, persis.CollectionServiceAccounts)

	svc = data.start(t)
	for name, entry := range map[string]ConfiguredServiceAccount{
		"account name":       configuredEntry("HOLDER", newConfiguredKey(t)),
		"issued key":         configuredEntry("first", issued.FullKey),
		"key without digest": configuredEntry("second", legacyKey),
		"key name":           configuredEntry("taken", newConfiguredKey(t)),
	} {
		require.Error(t, applyConfigured(data, svc, entry), name)
	}
	assert.Equal(t, before, data.records(t, persis.CollectionServiceAccounts), "a conflict changes nothing")
}

// An invalid entry fails before anything is written, also when it follows a
// valid one, and its error never holds the key.
func TestApplyConfiguredServiceAccountsRejectsInvalidEntries(t *testing.T) {
	key := newConfiguredKey(t)
	for name, change := range map[string]func(*ConfiguredServiceAccount){
		"blank name":        func(e *ConfiguredServiceAccount) { e.Name = " " },
		"duplicate name":    func(e *ConfiguredServiceAccount) { e.Name = "GOOD" },
		"same key":          func(e *ConfiguredServiceAccount) { e.Key = key },
		"invalid role":      func(e *ConfiguredServiceAccount) { e.Role = "root" },
		"no surfaces":       func(e *ConfiguredServiceAccount) { e.AllowedSurfaces = nil },
		"invalid surface":   func(e *ConfiguredServiceAccount) { e.AllowedSurfaces = []auth.APIKeySurface{"ftp"} },
		"wrong prefix":      func(e *ConfiguredServiceAccount) { e.Key = "other_" + strings.Repeat("a", 40) },
		"short key":         func(e *ConfiguredServiceAccount) { e.Key = apiKeyPrefix + strings.Repeat("a", 31) },
		"long key":          func(e *ConfiguredServiceAccount) { e.Key = apiKeyPrefix + strings.Repeat("a", 68) },
		"invalid character": func(e *ConfiguredServiceAccount) { e.Key = apiKeyPrefix + strings.Repeat("a", 39) + "+" },
	} {
		t.Run(name, func(t *testing.T) {
			data := newKeyData()
			bad := configuredEntry("bad", newConfiguredKey(t))
			change(&bad)
			err := applyConfigured(data, data.start(t), configuredEntry("good", key), bad)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), bad.Key)
			assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
		})
	}
}

// failingKeyCreate refuses to store keys while fail is set.
type failingKeyCreate struct {
	auth.APIKeyStore
	fail bool
}

func (s *failingKeyCreate) Create(ctx context.Context, key *auth.APIKey) error {
	if s.fail {
		return errors.New("disk full")
	}
	return s.APIKeyStore.Create(ctx, key)
}

// An entry whose key cannot be stored leaves no account, the entries before
// it stay, and the next start creates it.
func TestApplyConfiguredServiceAccountsRollsBack(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	keys := &failingKeyCreate{APIKeyStore: svc.apiKeyStore}
	svc.apiKeyStore = keys
	firstKey, secondKey := newConfiguredKey(t), newConfiguredKey(t)
	first, second := configuredEntry("one", firstKey), configuredEntry("two", secondKey)

	require.NoError(t, applyConfigured(data, svc, first))
	keys.fail = true
	require.Error(t, applyConfigured(data, svc, first, second))
	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 1, "the failed account is removed")
	_, err := data.start(t).ValidateAPIKey(ctx, firstKey)
	require.NoError(t, err)

	keys.fail = false
	require.NoError(t, applyConfigured(data, svc, first, second))
	_, err = data.start(t).ValidateAPIKey(ctx, secondKey)
	require.NoError(t, err)
}
