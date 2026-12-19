// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

func newInitialKey(t *testing.T) string {
	t.Helper()
	parts, err := generateAPIKey(4)
	require.NoError(t, err)
	return parts.fullKey
}

func initialEntry(name, key string) InitialServiceAccount {
	return InitialServiceAccount{
		Name:            name,
		Role:            auth.RoleOperator,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
		AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceA2A},
		Key:             key,
	}
}

func provision(data *keyData, svc *Service, entries ...InitialServiceAccount) error {
	return svc.ProvisionInitialServiceAccounts(context.Background(), data.backend.Lock(persis.CollectionAPIKeys), entries)
}

func TestProvisionInitialServiceAccountsCreatesAccountAndKey(t *testing.T) {
	data := newKeyData()
	key := newInitialKey(t)
	require.NoError(t, provision(data, data.start(t), initialEntry("orqlet-a2a", key)))

	got, err := data.start(t).ValidateAPIKey(context.Background(), key)
	require.NoError(t, err)
	assert.Equal(t, "orqlet-a2a", got.Name)
	assert.Equal(t, "orqlet-a2a", got.ServiceAccountName)
	assert.Equal(t, auth.RoleOperator, got.Role)
	assert.Equal(t, []auth.APIKeySurface{auth.APIKeySurfaceA2A}, got.AllowedSurfaces)
	for _, collection := range []string{persis.CollectionAPIKeys, persis.CollectionServiceAccounts} {
		for _, record := range data.records(t, collection) {
			assert.NotContains(t, record, key)
		}
	}
}

// An existing account stays as it is: its revoked key is not recreated, it
// stays disabled, and a changed key or entry changes nothing.
func TestProvisionInitialServiceAccountsSkipsExistingAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	require.NoError(t, provision(data, svc, initialEntry("Orqlet", newInitialKey(t))))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.NoError(t, svc.DeleteAPIKey(ctx, accounts[0].Keys[0].ID))
	disabled := true
	_, err = svc.UpdateServiceAccount(ctx, accounts[0].Account.ID, UpdateServiceAccountInput{Disabled: &disabled})
	require.NoError(t, err)
	before := data.records(t, persis.CollectionServiceAccounts)

	changed := initialEntry("orqlet", newInitialKey(t))
	changed.Role = auth.RoleViewer
	require.NoError(t, provision(data, data.start(t), changed))

	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
	assert.Equal(t, before, data.records(t, persis.CollectionServiceAccounts))
}

// A provisioned key is recognized by its value, so renaming its account does
// not make the next start fail on the key's name.
func TestProvisionInitialServiceAccountsSkipsRenamedAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	entry := initialEntry("orqlet", newInitialKey(t))
	require.NoError(t, provision(data, svc, entry))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	renamed := "renamed"
	_, err = svc.UpdateServiceAccount(ctx, accounts[0].Account.ID, UpdateServiceAccountInput{Name: &renamed})
	require.NoError(t, err)
	before := data.records(t, persis.CollectionServiceAccounts)

	require.NoError(t, provision(data, data.start(t), entry))

	assert.Equal(t, before, data.records(t, persis.CollectionServiceAccounts))
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 1)
}

// A disabled account keeps its key, so the key is recognized and nothing is
// created, also after the account was renamed.
func TestProvisionInitialServiceAccountsSkipsDisabledRenamedAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	entry := initialEntry("orqlet", newInitialKey(t))
	require.NoError(t, provision(data, svc, entry))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	renamed, disabled := "renamed", true
	_, err = svc.UpdateServiceAccount(ctx, accounts[0].Account.ID, UpdateServiceAccountInput{Name: &renamed, Disabled: &disabled})
	require.NoError(t, err)

	require.NoError(t, provision(data, data.start(t), entry))

	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 1)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 1)
}

// An invalid entry fails before anything is written, also when it follows a
// valid one, and its error never holds the key.
func TestProvisionInitialServiceAccountsRejectsInvalidEntries(t *testing.T) {
	key := newInitialKey(t)
	for name, change := range map[string]func(*InitialServiceAccount){
		"blank name":          func(e *InitialServiceAccount) { e.Name = " " },
		"duplicate name":      func(e *InitialServiceAccount) { e.Name = "GOOD" },
		"same key":            func(e *InitialServiceAccount) { e.Key = key },
		"invalid role":        func(e *InitialServiceAccount) { e.Role = "root" },
		"no workspace access": func(e *InitialServiceAccount) { e.WorkspaceAccess = nil },
		"no surfaces":         func(e *InitialServiceAccount) { e.AllowedSurfaces = nil },
		"invalid surface":     func(e *InitialServiceAccount) { e.AllowedSurfaces = []auth.APIKeySurface{"ftp"} },
		"wrong prefix":        func(e *InitialServiceAccount) { e.Key = "other_" + e.Key[len(apiKeyPrefix):] },
		"not base58":          func(e *InitialServiceAccount) { e.Key = e.Key[:20] + "0" + e.Key[21:] },
		"wrong length":        func(e *InitialServiceAccount) { e.Key = apiKeyPrefix + stringutil.Base58Encode(make([]byte, 31)) },
	} {
		t.Run(name, func(t *testing.T) {
			data := newKeyData()
			bad := initialEntry("bad", newInitialKey(t))
			change(&bad)
			err := provision(data, data.start(t), initialEntry("good", key), bad)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), bad.Key)
			assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
		})
	}
}

// A stored key blocks an entry by its value or its name, whatever its
// account, expiry or digest, unless provisioning stored it.
func TestProvisionInitialServiceAccountsRefusesCollisions(t *testing.T) {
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

	legacyKey := newInitialKey(t)
	parts, err := hashAPIKey(legacyKey, 4)
	require.NoError(t, err)
	legacy := auth.APIKeyForStorage{ID: "legacy", Name: "legacy", Role: auth.RoleViewer, KeyHash: parts.keyHash, KeyPrefix: parts.keyPrefix}
	stored, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, data.backend.Collection(persis.CollectionAPIKeys).Create(ctx, &persis.Record{ID: legacy.ID, Data: stored}))

	svc = data.start(t)
	for name, entry := range map[string]InitialServiceAccount{
		"issued key":         initialEntry("first", issued.FullKey),
		"key name":           initialEntry("taken", newInitialKey(t)),
		"key without digest": initialEntry("second", legacyKey),
	} {
		require.Error(t, provision(data, svc, entry), name)
	}
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	assert.Len(t, accounts, 1, "collisions create nothing")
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

// A failed entry leaves nothing behind, earlier entries stay usable, and a
// retry creates the failed one.
func TestProvisionInitialServiceAccountsRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	keys := &failingKeyCreate{APIKeyStore: svc.apiKeyStore}
	svc.apiKeyStore = keys
	firstKey, secondKey := newInitialKey(t), newInitialKey(t)
	first, second := initialEntry("one", firstKey), initialEntry("two", secondKey)

	require.NoError(t, provision(data, svc, first))
	keys.fail = true
	require.Error(t, provision(data, svc, first, second))
	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 1, "the failed account is removed")
	_, err := data.start(t).ValidateAPIKey(ctx, firstKey)
	require.NoError(t, err)

	keys.fail = false
	require.NoError(t, provision(data, svc, first, second))
	_, err = data.start(t).ValidateAPIKey(ctx, secondKey)
	require.NoError(t, err)
}

type lostLease struct{ persis.Lock }

func (l lostLease) Do(ctx context.Context, fn func(held func() error) error) error {
	return l.Lock.Do(ctx, func(func() error) error {
		return fn(func() error { return errors.New("lock lost") })
	})
}

func TestProvisionInitialServiceAccountsStopsWhenLeaseLost(t *testing.T) {
	data := newKeyData()
	err := data.start(t).ProvisionInitialServiceAccounts(context.Background(),
		lostLease{data.backend.Lock(persis.CollectionAPIKeys)},
		[]InitialServiceAccount{initialEntry("a", newInitialKey(t))})
	require.Error(t, err)
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
}
