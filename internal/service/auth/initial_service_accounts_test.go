// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

func newInitialKey(t *testing.T) string {
	t.Helper()
	raw := make([]byte, apiKeyRandomBytes)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	raw[0] |= 1 // keeps the encoding free of leading-zero ambiguity
	return apiKeyPrefix + stringutil.Base58Encode(raw)
}

func writeKeyFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func initialEntry(t *testing.T, name, key string) InitialServiceAccount {
	t.Helper()
	return InitialServiceAccount{
		Name:            name,
		Role:            auth.RoleOperator,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
		AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceA2A},
		KeyFile:         writeKeyFile(t, key+"\n"),
	}
}

func TestParseInitialAPIKey(t *testing.T) {
	key := newInitialKey(t)
	for _, content := range []string{key, key + "\n", key + "\r\n\r\n"} {
		got, err := ParseInitialAPIKey([]byte(content))
		require.NoError(t, err)
		assert.Equal(t, key, got)
	}

	short := apiKeyPrefix + stringutil.Base58Encode(make([]byte, 31))
	long := apiKeyPrefix + stringutil.Base58Encode(append([]byte{1}, make([]byte, 32)...))
	for name, content := range map[string]string{
		"empty":           "",
		"only newline":    "\n",
		"leading space":   " " + key,
		"trailing space":  key + " ",
		"inner space":     key[:20] + " " + key[20:],
		"no prefix":       strings.TrimPrefix(key, apiKeyPrefix),
		"wrong prefix":    "other_" + strings.TrimPrefix(key, apiKeyPrefix),
		"bad character":   key[:20] + "0" + key[21:],
		"too short":       short,
		"too long":        long,
		"webhook token":   "dagu_wh_" + strings.TrimPrefix(key, apiKeyPrefix),
		"tab":             key + "\t",
		"embedded return": key + "\rx",
	} {
		_, err := ParseInitialAPIKey([]byte(content))
		require.Error(t, err, name)
		if trimmed := strings.TrimSpace(content); trimmed != "" {
			assert.NotContains(t, err.Error(), trimmed, name)
		}
	}
}

func TestProvisionInitialServiceAccountsCreatesAccountAndKey(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	key := newInitialKey(t)
	entry := initialEntry(t, "orqlet-a2a", key)

	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, data.backend.Lock(persis.CollectionAPIKeys), []InitialServiceAccount{entry}))

	// Another service on the same data, started afterwards, accepts the key.
	other := data.start(t)
	got, err := other.ValidateAPIKey(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, "orqlet-a2a", got.Name)
	assert.Equal(t, "orqlet-a2a", got.ServiceAccountName)
	assert.Equal(t, auth.RoleOperator, got.Role)
	assert.Equal(t, []auth.APIKeySurface{auth.APIKeySurfaceA2A}, got.AllowedSurfaces)

	for _, record := range data.records(t, persis.CollectionAPIKeys) {
		assert.NotContains(t, record, key)
	}
	for _, record := range data.records(t, persis.CollectionServiceAccounts) {
		assert.NotContains(t, record, key)
	}
}

func TestProvisionInitialServiceAccountsSkipsExisting(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	key := newInitialKey(t)
	entry := initialEntry(t, "Orqlet", key)
	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{entry}))

	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Len(t, accounts[0].Keys, 1)

	// A revoked key is not recreated, and a changed file does not rotate it.
	require.NoError(t, svc.apiKeyStore.Delete(ctx, accounts[0].Keys[0].ID))
	disabled := true
	_, err = svc.UpdateServiceAccount(ctx, accounts[0].Account.ID, UpdateServiceAccountInput{Disabled: &disabled})
	require.NoError(t, err)
	before := data.records(t, persis.CollectionServiceAccounts)

	renamed := initialEntry(t, "orqlet", newInitialKey(t))
	renamed.Role = auth.RoleViewer
	require.NoError(t, data.start(t).ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{renamed}))

	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
	assert.Equal(t, before, data.records(t, persis.CollectionServiceAccounts))
}

func TestProvisionInitialServiceAccountsValidatesEveryEntry(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	good := initialEntry(t, "good", newInitialKey(t))

	missing := initialEntry(t, "missing", newInitialKey(t))
	missing.KeyFile = filepath.Join(t.TempDir(), "absent")
	badKey := initialEntry(t, "bad", "dagu_secretvalue0")
	noSurface := initialEntry(t, "nosurface", newInitialKey(t))
	noSurface.AllowedSurfaces = nil
	badRole := initialEntry(t, "badrole", newInitialKey(t))
	badRole.Role = "root"
	shared := newInitialKey(t)

	for name, entries := range map[string][]InitialServiceAccount{
		"missing file":   {good, missing},
		"invalid key":    {good, badKey},
		"no surfaces":    {good, noSurface},
		"invalid role":   {good, badRole},
		"duplicate name": {good, initialEntry(t, "GOOD", newInitialKey(t))},
		"same key":       {initialEntry(t, "one", shared), initialEntry(t, "two", shared)},
	} {
		err := svc.ProvisionInitialServiceAccounts(ctx, lock, entries)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "secretvalue0", name)
		assert.Empty(t, data.records(t, persis.CollectionServiceAccounts), name+": nothing is created")
	}

	// An existing account's file is validated too.
	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{good}))
	require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{
		{Name: "good", Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess(),
			AllowedSurfaces: good.AllowedSurfaces, KeyFile: missing.KeyFile},
	}))
}

func TestProvisionInitialServiceAccountsRefusesCollisions(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	first := newInitialKey(t)
	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{initialEntry(t, "first", first)}))

	// The same key under another account name.
	err := svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{initialEntry(t, "second", first)})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), first)

	// A key named like the entry, under another account.
	account, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: "holder", Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess(),
	}, "admin")
	require.NoError(t, err)
	_, err = svc.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name: "third", AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST},
	}, "admin")
	require.NoError(t, err)
	require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{initialEntry(t, "third", newInitialKey(t))}))

	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	assert.Len(t, accounts, 2, "no account is created or renamed for a collision")
}

func TestProvisionInitialServiceAccountsRefusesLegacyKeyWithoutDigest(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	key := newInitialKey(t)
	parts, err := hashAPIKey(key, 4)
	require.NoError(t, err)
	legacy := auth.APIKeyForStorage{ID: "legacy", Name: "legacy", Role: auth.RoleViewer, CreatedBy: "admin"}
	legacy.KeyHash, legacy.KeyPrefix = parts.keyHash, parts.keyPrefix
	stored, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, data.backend.Collection(persis.CollectionAPIKeys).Create(ctx, &persis.Record{ID: legacy.ID, Data: stored}))

	svc := data.start(t)
	err = svc.ProvisionInitialServiceAccounts(ctx, data.backend.Lock(persis.CollectionAPIKeys), []InitialServiceAccount{initialEntry(t, "new", key)})
	require.Error(t, err)
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
}

func TestProvisionInitialServiceAccountsKeepsEarlierEntriesOnFailure(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	first := newInitialKey(t)
	second := newInitialKey(t)
	one := initialEntry(t, "one", first)
	two := initialEntry(t, "two", second)

	// A stored key named "two" makes the second creation fail after the
	// first entry succeeded.
	holder, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: "holder", Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess(),
	}, "admin")
	require.NoError(t, err)
	blocker, err := svc.CreateServiceAccountKey(ctx, holder.ID, CreateServiceAccountKeyInput{
		Name: "two", AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST},
	}, "admin")
	require.NoError(t, err)

	require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{one, two}))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	var names []string
	for _, account := range accounts {
		names = append(names, account.Account.Name)
	}
	assert.ElementsMatch(t, []string{"holder", "one"}, names, "the failed entry leaves no account")
	_, err = svc.ValidateAPIKey(ctx, first)
	require.NoError(t, err)

	// After the conflict is gone, a retry skips the first and creates the second.
	require.NoError(t, svc.DeleteAPIKey(ctx, blocker.APIKey.ID))
	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{one, two}))
	_, err = data.start(t).ValidateAPIKey(ctx, second)
	require.NoError(t, err)
	keys, err := svc.apiKeyStore.List(ctx)
	require.NoError(t, err)
	assert.Len(t, keys, 2)
}

func TestProvisionInitialServiceAccountsConcurrentStarts(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	key := newInitialKey(t)
	entries := []InitialServiceAccount{initialEntry(t, "one", key), initialEntry(t, "two", newInitialKey(t))}
	services := []*Service{data.start(t), data.start(t), data.start(t)}

	var wg sync.WaitGroup
	errs := make([]error, len(services))
	for i, svc := range services {
		wg.Go(func() { errs[i] = svc.ProvisionInitialServiceAccounts(ctx, lock, entries) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}

	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 2)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 2)
}

func TestProvisionInitialServiceAccountsRejectsAmbiguousNames(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lock := data.backend.Lock(persis.CollectionAPIKeys)

	for name, entries := range map[string][]InitialServiceAccount{
		"surrounding whitespace": {initialEntry(t, " bot ", newInitialKey(t))},
		"simple case folding":    {initialEntry(t, "S", newInitialKey(t)), initialEntry(t, "ſ", newInitialKey(t))},
	} {
		require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lock, entries), name)
		assert.Empty(t, data.records(t, persis.CollectionServiceAccounts), name)
	}
}

// failAfterAccountCreate stores an account and then reports a failure, as a
// failed directory sync does.
type failAfterAccountCreate struct {
	auth.ServiceAccountStore
	fail bool
}

func (s *failAfterAccountCreate) Create(ctx context.Context, account *auth.ServiceAccount) error {
	if err := s.ServiceAccountStore.Create(ctx, account); err != nil {
		return err
	}
	if s.fail {
		return errors.New("sync failed")
	}
	return nil
}

// An account stored by a create that then fails is removed, so a retry
// creates the account with its key instead of skipping a keyless one.
func TestProvisionInitialServiceAccountsRollsBackLateAccountFailure(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	failing := &failAfterAccountCreate{ServiceAccountStore: svc.serviceAccountStore, fail: true}
	svc.serviceAccountStore = failing
	lock := data.backend.Lock(persis.CollectionAPIKeys)
	key := newInitialKey(t)
	entry := initialEntry(t, "late", key)

	require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{entry}))
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))

	failing.fail = false
	require.NoError(t, svc.ProvisionInitialServiceAccounts(ctx, lock, []InitialServiceAccount{entry}))
	_, err := data.start(t).ValidateAPIKey(ctx, key)
	require.NoError(t, err)
}

// A lost outer lease stops the entry before it writes.
func TestProvisionInitialServiceAccountsStopsWhenLeaseLost(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	lost := lostLease{Lock: data.backend.Lock(persis.CollectionAPIKeys)}

	require.Error(t, svc.ProvisionInitialServiceAccounts(ctx, lost, []InitialServiceAccount{initialEntry(t, "a", newInitialKey(t))}))
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
}

type lostLease struct{ persis.Lock }

func (l lostLease) Do(ctx context.Context, fn func(held func() error) error) error {
	return l.Lock.Do(ctx, func(func() error) error {
		return fn(func() error { return errors.New("lock lost") })
	})
}
