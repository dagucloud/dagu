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
	raw[0] |= 1
	return apiKeyPrefix + stringutil.Base58Encode(raw)
}

// initialEntry returns an entry whose key file holds key and a newline.
func initialEntry(t *testing.T, name, key string) auth.InitialServiceAccount {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(path, []byte(key+"\n"), 0o600))
	return auth.InitialServiceAccount{
		Name:            name,
		Role:            auth.RoleOperator,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
		AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceA2A},
		APIKeyFile:      path,
	}
}

func provision(t *testing.T, data *keyData, svc *Service, entries ...auth.InitialServiceAccount) error {
	t.Helper()
	return svc.ProvisionInitialServiceAccounts(context.Background(), data.backend.Lock(persis.CollectionAPIKeys), entries)
}

func TestReadInitialAPIKey(t *testing.T) {
	key := newInitialKey(t)
	read := func(content string) (string, error) {
		path := filepath.Join(t.TempDir(), "key")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return readInitialAPIKey(path)
	}
	for _, content := range []string{key, key + "\n", key + "\r\n\r\n"} {
		got, err := read(content)
		require.NoError(t, err)
		assert.Equal(t, key, got)
	}

	for name, content := range map[string]string{
		"empty":          "",
		"oversized":      key + strings.Repeat("\n", 300),
		"leading space":  " " + key,
		"trailing space": key + " ",
		"inner space":    key[:20] + " " + key[20:],
		"wrong prefix":   "other_" + key[len(apiKeyPrefix):],
		"bad character":  key[:20] + "0" + key[21:],
		"too short":      apiKeyPrefix + stringutil.Base58Encode(make([]byte, 31)),
		"too long":       apiKeyPrefix + stringutil.Base58Encode(append([]byte{1}, make([]byte, 32)...)),
	} {
		_, err := read(content)
		require.Error(t, err, name)
		if content != "" {
			assert.NotContains(t, err.Error(), content, name)
		}
	}
	_, err := readInitialAPIKey(filepath.Join(t.TempDir(), "absent"))
	require.Error(t, err)
}

func TestProvisionInitialServiceAccountsCreatesAccountAndKey(t *testing.T) {
	data := newKeyData()
	key := newInitialKey(t)
	require.NoError(t, provision(t, data, data.start(t), initialEntry(t, "orqlet-a2a", key)))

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
// stays disabled, and a changed file or entry changes nothing.
func TestProvisionInitialServiceAccountsSkipsExisting(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	require.NoError(t, provision(t, data, svc, initialEntry(t, "Orqlet", newInitialKey(t))))
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.NoError(t, svc.apiKeyStore.Delete(ctx, accounts[0].Keys[0].ID))
	disabled := true
	_, err = svc.UpdateServiceAccount(ctx, accounts[0].Account.ID, UpdateServiceAccountInput{Disabled: &disabled})
	require.NoError(t, err)
	before := data.records(t, persis.CollectionServiceAccounts)

	changed := initialEntry(t, "orqlet", newInitialKey(t))
	changed.Role = auth.RoleViewer
	require.NoError(t, provision(t, data, data.start(t), changed))

	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
	assert.Equal(t, before, data.records(t, persis.CollectionServiceAccounts))
}

func TestProvisionInitialServiceAccountsRejectsInvalidEntries(t *testing.T) {
	good := func(t *testing.T) auth.InitialServiceAccount { return initialEntry(t, "good", newInitialKey(t)) }
	mutate := func(t *testing.T, change func(*auth.InitialServiceAccount)) auth.InitialServiceAccount {
		entry := good(t)
		change(&entry)
		return entry
	}
	for name, entries := range map[string]func(t *testing.T) []auth.InitialServiceAccount{
		"empty name": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.Name = "" })}
		},
		"overlong name": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.Name = strings.Repeat("n", 65) })}
		},
		"no key file": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.APIKeyFile = "" })}
		},
		"surrounding whitespace": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.Name = " bot " })}
		},
		"duplicate name": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{good(t), initialEntry(t, "GOOD", newInitialKey(t))}
		},
		"case folding duplicate": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{initialEntry(t, "S", newInitialKey(t)), initialEntry(t, "ſ", newInitialKey(t))}
		},
		"no surfaces": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.AllowedSurfaces = nil })}
		},
		"invalid surface": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.AllowedSurfaces = []auth.APIKeySurface{"ftp"} })}
		},
		"invalid role": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.Role = "root" })}
		},
		"no workspace access": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{mutate(t, func(e *auth.InitialServiceAccount) { e.WorkspaceAccess = nil })}
		},
		"missing file after a valid entry": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{good(t), mutate(t, func(e *auth.InitialServiceAccount) {
				e.Name, e.APIKeyFile = "other", filepath.Join(t.TempDir(), "absent")
			})}
		},
		"same key in two entries": func(t *testing.T) []auth.InitialServiceAccount {
			key := newInitialKey(t)
			return []auth.InitialServiceAccount{initialEntry(t, "one", key), initialEntry(t, "two", key)}
		},
		"invalid key": func(t *testing.T) []auth.InitialServiceAccount {
			return []auth.InitialServiceAccount{initialEntry(t, "bad", "dagu_secretvalue0")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			data := newKeyData()
			err := provision(t, data, data.start(t), entries(t)...)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "secretvalue0")
			assert.Empty(t, data.records(t, persis.CollectionServiceAccounts), "nothing is written")
		})
	}
}

// A stored key blocks an entry by its value or its name, whatever its
// account, expiry or digest.
func TestProvisionInitialServiceAccountsRefusesCollisions(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	first := newInitialKey(t)
	require.NoError(t, provision(t, data, svc, initialEntry(t, "first", first)))
	account, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: "holder", Role: auth.RoleViewer, WorkspaceAccess: auth.AllWorkspaceAccess(),
	}, "admin")
	require.NoError(t, err)
	_, err = svc.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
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
	for name, entry := range map[string]auth.InitialServiceAccount{
		"same key":           initialEntry(t, "second", first),
		"key name":           initialEntry(t, "taken", newInitialKey(t)),
		"key without digest": initialEntry(t, "third", legacyKey),
	} {
		require.Error(t, provision(t, data, svc, entry), name)
	}
	accounts, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	assert.Len(t, accounts, 2, "collisions create nothing")
}

// failAfterAccountCreate stores an account and then reports a failure, as a
// failed directory sync does.
type failAfterAccountCreate struct {
	auth.ServiceAccountStore
	fail bool
}

func (s *failAfterAccountCreate) Create(ctx context.Context, account *auth.ServiceAccount) error {
	if err := s.ServiceAccountStore.Create(ctx, account); err != nil || !s.fail {
		return err
	}
	return errors.New("sync failed")
}

// A failed entry leaves nothing behind, earlier entries stay usable, and a
// retry creates the failed one.
func TestProvisionInitialServiceAccountsRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	failing := &failAfterAccountCreate{ServiceAccountStore: svc.serviceAccountStore}
	svc.serviceAccountStore = failing
	firstKey, secondKey := newInitialKey(t), newInitialKey(t)
	first, second := initialEntry(t, "one", firstKey), initialEntry(t, "two", secondKey)

	require.NoError(t, provision(t, data, svc, first))
	failing.fail = true
	require.Error(t, provision(t, data, svc, first, second))
	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 1, "the failed account is removed")
	_, err := data.start(t).ValidateAPIKey(ctx, firstKey)
	require.NoError(t, err)

	failing.fail = false
	require.NoError(t, provision(t, data, svc, first, second))
	_, err = data.start(t).ValidateAPIKey(ctx, secondKey)
	require.NoError(t, err)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 2)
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
		[]auth.InitialServiceAccount{initialEntry(t, "a", newInitialKey(t))})
	require.Error(t, err)
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
}

func TestProvisionInitialServiceAccountsConcurrentStarts(t *testing.T) {
	data := newKeyData()
	keys := []string{newInitialKey(t), newInitialKey(t)}
	entries := []auth.InitialServiceAccount{initialEntry(t, "one", keys[0]), initialEntry(t, "two", keys[1])}
	services := []*Service{data.start(t), data.start(t), data.start(t)}

	var wg sync.WaitGroup
	errs := make([]error, len(services))
	for i, svc := range services {
		wg.Go(func() { errs[i] = provision(t, data, svc, entries...) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 2)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 2)

	// Each service, started before any key existed, accepts every key.
	for _, svc := range services {
		for _, key := range keys {
			_, err := svc.ValidateAPIKey(context.Background(), key)
			require.NoError(t, err)
		}
	}
}
