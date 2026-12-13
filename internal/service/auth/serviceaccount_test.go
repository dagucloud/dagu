// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

// keyData is a data directory's API keys and service accounts, which each
// service started on it shares, as processes do.
type keyData struct {
	backend *testutil.MemoryBackend
	secrets map[string]string
}

func newKeyData() *keyData {
	return &keyData{backend: testutil.NewMemoryBackend(), secrets: map[string]string{}}
}

// write stores key as an earlier release wrote it, with a new secret.
func (d *keyData) write(t *testing.T, key auth.APIKeyForStorage) {
	t.Helper()
	parts, err := generateAPIKey(4)
	require.NoError(t, err)
	key.KeyHash, key.KeyDigest, key.KeyPrefix = parts.keyHash, parts.keyDigest, parts.keyPrefix
	data, err := json.Marshal(key)
	require.NoError(t, err)
	require.NoError(t, d.backend.Collection(persis.CollectionAPIKeys).Create(context.Background(), &persis.Record{
		ID: key.ID, Data: data, CreatedAt: key.CreatedAt, UpdatedAt: key.UpdatedAt,
	}))
	d.secrets[key.ID] = parts.fullKey
}

func (d *keyData) accounts() *persiststore.ServiceAccountStore {
	return persiststore.NewServiceAccountStore(
		d.backend.Collection(persis.CollectionServiceAccounts),
		d.backend.Lock(persis.CollectionServiceAccounts),
	)
}

// start opens a service on the data, as a starting process does, without
// syncing its accounts.
func (d *keyData) start(t *testing.T) *Service {
	t.Helper()
	keys, err := persiststore.NewAPIKeyStore(d.backend.Collection(persis.CollectionAPIKeys))
	require.NoError(t, err)
	svc := newTestServiceWithAPIKeyStore(t, keys)
	svc.serviceAccountStore = d.accounts()
	return svc
}

func (d *keyData) storedKey(t *testing.T, id string) auth.APIKeyForStorage {
	t.Helper()
	rec, err := d.backend.Collection(persis.CollectionAPIKeys).Get(context.Background(), id)
	require.NoError(t, err)
	var key auth.APIKeyForStorage
	require.NoError(t, json.Unmarshal(rec.Data, &key))
	return key
}

func (d *keyData) records(t *testing.T, collection string) map[string]string {
	t.Helper()
	page, err := d.backend.Collection(collection).List(context.Background(), persis.ListQuery{})
	require.NoError(t, err)
	out := map[string]string{}
	for _, rec := range page.Records {
		out[rec.ID] = string(rec.Data)
	}
	return out
}

func storedServiceAccountKey(id, name, accountName string, role auth.Role, createdAt time.Time) auth.APIKeyForStorage {
	return auth.APIKeyForStorage{
		ID:                 id,
		Name:               name,
		Role:               role,
		WorkspaceAccess:    auth.AllWorkspaceAccess(),
		AttributionClass:   auth.APIKeyAttributionServiceAccount,
		ServiceAccountID:   "api_key:" + id,
		ServiceAccountName: accountName,
		CreatedAt:          createdAt,
		UpdatedAt:          createdAt,
		CreatedBy:          "admin-id",
	}
}

// Keys as the release before service accounts stored them get accounts
// with the subject ID and access they had, and authenticate as before.
func TestSyncServiceAccountsMigratesKeys(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	scoped := storedServiceAccountKey("k-scoped", "scoped", "ci", auth.RoleViewer, t0.Add(2*time.Hour))
	scoped.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleOperator}}}
	data.write(t, scoped)
	// The older key keeps the name both keys share.
	data.write(t, storedServiceAccountKey("k-old", "old", "ci", auth.RoleDeveloper, t0.Add(time.Hour)))
	// A key of the release before attribution has no class and no account
	// fields.
	data.write(t, auth.APIKeyForStorage{ID: "k-legacy", Name: "legacy", Role: auth.RoleAdmin, CreatedAt: t0, UpdatedAt: t0})
	data.write(t, storedServiceAccountKey("k-blank", "blank-name", " ", auth.RoleOperator, t0.Add(3*time.Hour)))
	data.write(t, auth.APIKeyForStorage{
		ID: "k-user", Name: "user", Role: auth.RoleViewer, CreatedAt: t0,
		AttributionClass: auth.APIKeyAttributionUserOwned, OwnerUserID: "u1", OwnerUsername: "alice",
	})

	svc := data.start(t)
	require.NoError(t, svc.SyncServiceAccounts(ctx))

	accounts, err := data.accounts().List(ctx)
	require.NoError(t, err)
	byID := map[string]*auth.ServiceAccount{}
	for _, account := range accounts {
		byID[account.ID] = account
	}
	require.Len(t, byID, 4, "a user's key gets no account")
	assert.Equal(t, "ci", byID["api_key:k-old"].Name)
	assert.Equal(t, "ci-2", byID["api_key:k-scoped"].Name)
	assert.Equal(t, "legacy", byID["api_key:k-legacy"].Name)
	assert.Equal(t, "blank-name", byID["api_key:k-blank"].Name)
	assert.Equal(t, scoped.WorkspaceAccess, byID["api_key:k-scoped"].WorkspaceAccess)
	assert.Equal(t, t0.Add(time.Hour), byID["api_key:k-old"].CreatedAt)
	assert.Equal(t, "admin-id", byID["api_key:k-old"].CreatedBy)
	assert.False(t, byID["api_key:k-old"].Disabled)
	assert.Equal(t, "ci-2", data.storedKey(t, "k-scoped").ServiceAccountName, "the copy names the account")

	tests := []struct {
		id   string
		role auth.Role
		name string
	}{
		{"k-old", auth.RoleDeveloper, "ci"},
		{"k-scoped", auth.RoleViewer, "ci-2"},
		{"k-legacy", auth.RoleAdmin, "legacy"},
	}
	for _, tt := range tests {
		key, err := svc.ValidateAPIKey(ctx, data.secrets[tt.id])
		require.NoError(t, err, tt.id)
		user, ok := auth.UserForAPIKeyAttribution(key)
		require.True(t, ok)
		assert.Equal(t, "api_key:"+tt.id, user.ID)
		assert.Equal(t, tt.name, user.Username)
		assert.Equal(t, tt.role, user.Role)
	}

	accountRecords := data.records(t, persis.CollectionServiceAccounts)
	keyRecords := data.records(t, persis.CollectionAPIKeys)
	require.NoError(t, data.start(t).SyncServiceAccounts(ctx))
	assert.Equal(t, accountRecords, data.records(t, persis.CollectionServiceAccounts), "a second run changes nothing")
	assert.Equal(t, keyRecords, data.records(t, persis.CollectionAPIKeys))
}

// Access the account store refuses gives no account; the key fails as an
// unknown key, and the other keys still get theirs.
func TestSyncServiceAccountsSkipsInvalidAccess(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	now := time.Now().UTC()
	invalid := storedServiceAccountKey("k-bad", "bad", "bad", auth.RoleDeveloper, now)
	invalid.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleOperator}}}
	data.write(t, invalid)
	data.write(t, storedServiceAccountKey("k-good", "good", "good", auth.RoleViewer, now))

	svc := data.start(t)
	require.NoError(t, svc.SyncServiceAccounts(ctx))

	_, err := svc.ValidateAPIKey(ctx, data.secrets["k-bad"])
	assert.ErrorIs(t, err, ErrInvalidAPIKey)
	_, err = svc.ValidateAPIKey(ctx, data.secrets["k-good"])
	assert.NoError(t, err)
}

// Processes that start together on the same data create each account once.
func TestSyncServiceAccountsConcurrentStarts(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	now := time.Now().UTC()
	for _, id := range []string{"a", "b", "c", "d"} {
		data.write(t, storedServiceAccountKey(id, id, "shared", auth.RoleViewer, now))
	}
	services := []*Service{data.start(t), data.start(t), data.start(t)}

	var wg sync.WaitGroup
	errs := make([]error, len(services))
	for i, svc := range services {
		wg.Go(func() { errs[i] = svc.SyncServiceAccounts(ctx) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}

	accounts, err := data.accounts().List(ctx)
	require.NoError(t, err)
	var names []string
	for _, account := range accounts {
		names = append(names, account.Name)
	}
	assert.ElementsMatch(t, []string{"shared", "shared-2", "shared-3", "shared-4"}, names)
}

// A key whose copy an older release changed gets its account's access back
// in its stored record, wider or narrower, and a later start writes nothing.
func TestSyncServiceAccountsRewritesCopies(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	now := time.Now().UTC()
	data.write(t, storedServiceAccountKey("wider", "wider", "wider", auth.RoleViewer, now))
	data.write(t, storedServiceAccountKey("narrower", "narrower", "narrower", auth.RoleAdmin, now))
	require.NoError(t, data.start(t).SyncServiceAccounts(ctx))

	// An older release edits the copies after a downgrade.
	keys, err := persiststore.NewAPIKeyStore(data.backend.Collection(persis.CollectionAPIKeys))
	require.NoError(t, err)
	for id, role := range map[string]auth.Role{"wider": auth.RoleAdmin, "narrower": auth.RoleViewer} {
		key, err := keys.GetByID(ctx, id)
		require.NoError(t, err)
		key.Role = role
		require.NoError(t, keys.Update(ctx, key))
	}

	require.NoError(t, data.start(t).SyncServiceAccounts(ctx))
	assert.Equal(t, auth.RoleViewer, data.storedKey(t, "wider").Role)
	assert.Equal(t, auth.RoleAdmin, data.storedKey(t, "narrower").Role)

	before := data.records(t, persis.CollectionAPIKeys)
	counting := &hookedAPIKeyStore{APIKeyStore: keys}
	svc := data.start(t)
	svc.apiKeyStore = counting
	require.NoError(t, svc.SyncServiceAccounts(ctx))
	assert.Zero(t, counting.writes)
	assert.Equal(t, before, data.records(t, persis.CollectionAPIKeys))
}

// A change another process makes to a key after the start read the keys,
// such as a removed surface or a new name, outlives the rewrite of its copy.
func TestSyncServiceAccountsKeepsConcurrentEdit(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	stale := storedServiceAccountKey("k", "deploy", "ci", auth.RoleViewer, time.Now().UTC())
	stale.AllowedSurfaces = []auth.APIKeySurface{auth.APIKeySurfaceREST, auth.APIKeySurfaceA2A}
	data.write(t, stale)
	require.NoError(t, data.start(t).SyncServiceAccounts(ctx))
	keys, err := persiststore.NewAPIKeyStore(data.backend.Collection(persis.CollectionAPIKeys))
	require.NoError(t, err)
	key, err := keys.GetByID(ctx, "k")
	require.NoError(t, err)
	key.Role = auth.RoleAdmin
	require.NoError(t, keys.Update(ctx, key))

	svc := data.start(t)
	svc.apiKeyStore = &hookedAPIKeyStore{APIKeyStore: svc.apiKeyStore, afterList: func() {
		key, err := keys.GetByID(ctx, "k")
		require.NoError(t, err)
		key.Name = "deploy-renamed"
		key.AllowedSurfaces = []auth.APIKeySurface{auth.APIKeySurfaceREST}
		require.NoError(t, keys.Update(ctx, key))
	}}
	require.NoError(t, svc.SyncServiceAccounts(ctx))

	stored := data.storedKey(t, "k")
	assert.Equal(t, auth.RoleViewer, stored.Role, "the copy is rewritten")
	assert.Equal(t, "deploy-renamed", stored.Name)
	assert.Equal(t, []auth.APIKeySurface{auth.APIKeySurfaceREST}, stored.AllowedSurfaces)
}

// hookedAPIKeyStore counts key writes and runs afterList once the keys are
// listed.
type hookedAPIKeyStore struct {
	auth.APIKeyStore
	writes    int
	afterList func()
}

func (s *hookedAPIKeyStore) List(ctx context.Context) ([]*auth.APIKey, error) {
	keys, err := s.APIKeyStore.List(ctx)
	if s.afterList != nil {
		s.afterList()
	}
	return keys, err
}

func (s *hookedAPIKeyStore) Update(ctx context.Context, key *auth.APIKey) error {
	s.writes++
	return s.APIKeyStore.Update(ctx, key)
}

func (s *hookedAPIKeyStore) CopyServiceAccount(ctx context.Context, id string, account *auth.ServiceAccount) error {
	s.writes++
	return s.APIKeyStore.CopyServiceAccount(ctx, id, account)
}

// A request that goes away after its account write still writes the key's
// copy, so the account and the key agree.
// A key write the store refuses, here for a taken key name, also restores
// the account after the request went away.
func TestUpdateAPIKeyCanceledAfterAccountWrite(t *testing.T) {
	tests := []struct {
		name     string
		keyName  string
		wantRole auth.Role
	}{
		{name: "KeyWritten", wantRole: auth.RoleAdmin},
		{name: "KeyRefused", keyName: "taken", wantRole: auth.RoleViewer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := newKeyData()
			svc := data.start(t)
			created, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{Name: "ci", Role: auth.RoleViewer}, "admin-id")
			require.NoError(t, err)
			_, err = svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{Name: "taken", Role: auth.RoleViewer}, "admin-id")
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(context.Background())
			svc.serviceAccountStore = &cancelAfterUpdate{ServiceAccountStore: svc.serviceAccountStore, cancel: cancel}
			input := UpdateAPIKeyInput{Role: new(auth.RoleAdmin)}
			if tt.keyName != "" {
				input.Name = &tt.keyName
			}
			_, err = svc.UpdateAPIKey(ctx, created.APIKey.ID, input)
			if tt.keyName != "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			account, err := data.accounts().GetByID(context.Background(), created.APIKey.ServiceAccountID)
			require.NoError(t, err)
			assert.Equal(t, tt.wantRole, account.Role)
			assert.Equal(t, tt.wantRole, data.storedKey(t, created.APIKey.ID).Role)
		})
	}
}

// A change of a key's access through /api-keys writes only the account's
// access and name, so a disable another process wrote after the change read
// the account stays, also when a refused key write restores the account.
func TestUpdateAPIKeyKeepsConcurrentDisable(t *testing.T) {
	tests := []struct {
		name     string
		keyName  string
		wantRole auth.Role
	}{
		{name: "KeyWritten", wantRole: auth.RoleAdmin},
		{name: "KeyRefused", keyName: "taken", wantRole: auth.RoleViewer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			data := newKeyData()
			svc := data.start(t)
			created, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "ci", Role: auth.RoleViewer}, "admin-id")
			require.NoError(t, err)
			_, err = svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "taken", Role: auth.RoleViewer}, "admin-id")
			require.NoError(t, err)
			accountID := created.APIKey.ServiceAccountID

			// Another process disables the account just before this one writes it.
			svc.serviceAccountStore = &beforeAccountWrite{ServiceAccountStore: svc.serviceAccountStore, hook: func() {
				account, err := data.accounts().GetByID(ctx, accountID)
				require.NoError(t, err)
				account.Disabled = true
				require.NoError(t, data.accounts().Update(ctx, account))
			}}
			input := UpdateAPIKeyInput{Role: new(auth.RoleAdmin)}
			if tt.keyName != "" {
				input.Name = &tt.keyName
			}
			_, _ = svc.UpdateAPIKey(ctx, created.APIKey.ID, input)

			account, err := data.accounts().GetByID(ctx, accountID)
			require.NoError(t, err)
			assert.True(t, account.Disabled)
			assert.Equal(t, tt.wantRole, account.Role)
		})
	}
}

// A /api-keys change writes only the account fields it sets: a rename keeps
// a demotion another process wrote after the request read the account.
func TestUpdateAPIKeyKeepsConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	created, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "ci", Role: auth.RoleOperator}, "admin-id")
	require.NoError(t, err)
	accountID := created.APIKey.ServiceAccountID

	svc.serviceAccountStore = &beforeAccountWrite{ServiceAccountStore: svc.serviceAccountStore, hook: func() {
		account, err := data.accounts().GetByID(ctx, accountID)
		require.NoError(t, err)
		account.Role = auth.RoleViewer
		require.NoError(t, data.accounts().Update(ctx, account))
	}}
	key, err := svc.UpdateAPIKey(ctx, created.APIKey.ID, UpdateAPIKeyInput{ServiceAccountName: new("deploy")})
	require.NoError(t, err)

	account, err := data.accounts().GetByID(ctx, accountID)
	require.NoError(t, err)
	assert.Equal(t, "deploy", account.Name)
	assert.Equal(t, auth.RoleViewer, account.Role)
	assert.Equal(t, auth.RoleViewer, key.Role)
	assert.Equal(t, auth.RoleViewer, data.storedKey(t, created.APIKey.ID).Role)
}

// A key's access change through /api-keys checks the account as stored: a
// promotion another process wrote before the change refuses it, and a
// refused key write does not undo a demotion written after the change.
func TestUpdateAPIKeyAccountRaces(t *testing.T) {
	ctx := context.Background()
	refused := errors.New("refused")
	setRole := func(data *keyData, id string, role auth.Role) func() {
		return func() {
			account, err := data.accounts().GetByID(ctx, id)
			require.NoError(t, err)
			account.Role = role
			require.NoError(t, data.accounts().Update(ctx, account))
		}
	}
	start := func(t *testing.T) (*keyData, *Service, *CreateAPIKeyResult) {
		data := newKeyData()
		svc := data.start(t)
		created, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "ci", Role: auth.RoleViewer}, "admin-id")
		require.NoError(t, err)
		_, err = svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "taken", Role: auth.RoleViewer}, "admin-id")
		require.NoError(t, err)
		return data, svc, created
	}

	t.Run("PromotedBeforeTheWrite", func(t *testing.T) {
		data, svc, created := start(t)
		accountID := created.APIKey.ServiceAccountID
		svc.serviceAccountStore = &beforeAccountWrite{
			ServiceAccountStore: svc.serviceAccountStore, hook: setRole(data, accountID, auth.RoleAdmin),
		}
		_, err := svc.UpdateAPIKey(ctx, created.APIKey.ID, UpdateAPIKeyInput{
			Role: new(auth.RoleOperator),
			Check: func(before, _ *auth.ServiceAccount) error {
				if before.Role == auth.RoleAdmin {
					return refused
				}
				return nil
			},
		})
		require.ErrorIs(t, err, refused)
		account, err := data.accounts().GetByID(ctx, accountID)
		require.NoError(t, err)
		assert.Equal(t, auth.RoleAdmin, account.Role)
		assert.Equal(t, auth.RoleViewer, data.storedKey(t, created.APIKey.ID).Role, "the key is not written")
	})

	t.Run("DemotedAfterTheWrite", func(t *testing.T) {
		data, svc, created := start(t)
		accountID := created.APIKey.ServiceAccountID
		svc.serviceAccountStore = &afterAccountWrite{
			ServiceAccountStore: svc.serviceAccountStore, hook: setRole(data, accountID, auth.RoleOperator),
		}
		_, err := svc.UpdateAPIKey(ctx, created.APIKey.ID, UpdateAPIKeyInput{
			Role: new(auth.RoleAdmin), Name: new("taken"),
		})
		require.ErrorIs(t, err, auth.ErrAPIKeyAlreadyExists)
		account, err := data.accounts().GetByID(ctx, accountID)
		require.NoError(t, err)
		assert.Equal(t, auth.RoleOperator, account.Role, "the later demotion stays")
	})
}

// A refused key write restores the account as it was stored just before
// the change wrote it, so a demotion written after the change read the
// account, but before it wrote it, stays.
func TestUpdateAPIKeyRestoresStoredAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	created, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "ci", Role: auth.RoleDeveloper}, "admin-id")
	require.NoError(t, err)
	_, err = svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "taken", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)
	accountID := created.APIKey.ServiceAccountID

	svc.serviceAccountStore = &beforeAccountWrite{ServiceAccountStore: svc.serviceAccountStore, hook: func() {
		account, err := data.accounts().GetByID(ctx, accountID)
		require.NoError(t, err)
		account.Role = auth.RoleViewer
		require.NoError(t, data.accounts().Update(ctx, account))
	}}
	_, err = svc.UpdateAPIKey(ctx, created.APIKey.ID, UpdateAPIKeyInput{Role: new(auth.RoleAdmin), Name: new("taken")})
	require.ErrorIs(t, err, auth.ErrAPIKeyAlreadyExists)

	account, err := data.accounts().GetByID(ctx, accountID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, account.Role, "the demotion stays")
}

// afterAccountWrite runs hook once, after the first account write.
type afterAccountWrite struct {
	auth.ServiceAccountStore
	hook func()
}

func (s *afterAccountWrite) Modify(
	ctx context.Context, id string, mutate func(*auth.ServiceAccount) error,
) (*auth.ServiceAccount, error) {
	account, err := s.ServiceAccountStore.Modify(ctx, id, mutate)
	if s.hook != nil {
		s.hook()
		s.hook = nil
	}
	return account, err
}

// beforeAccountWrite runs hook once, before the first account write.
type beforeAccountWrite struct {
	auth.ServiceAccountStore
	hook func()
}

func (s *beforeAccountWrite) run() {
	if s.hook != nil {
		s.hook()
		s.hook = nil
	}
}

func (s *beforeAccountWrite) Update(ctx context.Context, account *auth.ServiceAccount) error {
	s.run()
	return s.ServiceAccountStore.Update(ctx, account)
}

func (s *beforeAccountWrite) Modify(
	ctx context.Context, id string, mutate func(*auth.ServiceAccount) error,
) (*auth.ServiceAccount, error) {
	s.run()
	return s.ServiceAccountStore.Modify(ctx, id, mutate)
}

type cancelAfterUpdate struct {
	auth.ServiceAccountStore
	cancel context.CancelFunc
}

func (s *cancelAfterUpdate) Update(ctx context.Context, account *auth.ServiceAccount) error {
	err := s.ServiceAccountStore.Update(ctx, account)
	s.cancel()
	return err
}

func (s *cancelAfterUpdate) Modify(
	ctx context.Context, id string, mutate func(*auth.ServiceAccount) error,
) (*auth.ServiceAccount, error) {
	account, err := s.ServiceAccountStore.Modify(ctx, id, mutate)
	s.cancel()
	return account, err
}

// A create refused after its account was stored, by the key store for a
// taken key name or by the caller's Admit, leaves neither the key nor the
// account, also when the request went away in between.
func TestCreateAPIKeyRefusedLeavesNothing(t *testing.T) {
	refused := errors.New("refused")
	tests := []struct {
		name    string
		keyName string
		admit   func(context.Context) error
		wantErr error
	}{
		{name: "KeyNameTaken", keyName: "taken", wantErr: auth.ErrAPIKeyAlreadyExists},
		{name: "AdmitRefuses", keyName: "ci-1", admit: func(context.Context) error { return refused }, wantErr: refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := newKeyData()
			svc := data.start(t)
			_, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{Name: "taken", Role: auth.RoleViewer}, "admin-id")
			require.NoError(t, err)
			accounts := data.records(t, persis.CollectionServiceAccounts)
			keys := data.records(t, persis.CollectionAPIKeys)

			ctx, cancel := context.WithCancel(context.Background())
			svc.serviceAccountStore = &cancelAfterCreate{ServiceAccountStore: svc.serviceAccountStore, cancel: cancel}
			_, err = svc.CreateAPIKey(ctx, CreateAPIKeyInput{
				Name: tt.keyName, Role: auth.RoleViewer, ServiceAccountName: "ci-bot", Admit: tt.admit,
			}, "admin-id")
			require.ErrorIs(t, err, tt.wantErr)

			assert.Equal(t, accounts, data.records(t, persis.CollectionServiceAccounts))
			assert.Equal(t, keys, data.records(t, persis.CollectionAPIKeys))
		})
	}
}

// A new name or access is copied onto every key of the account, also when
// the request goes away after the account write. Keys of other accounts
// keep theirs.
func TestUpdateServiceAccountCopiesToKeys(t *testing.T) {
	data := newKeyData()
	svc := data.start(t)
	first, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{
		Name: "ci-1", Role: auth.RoleOperator, ServiceAccountName: "ci-bot",
	}, "admin-id")
	require.NoError(t, err)
	accountID := first.APIKey.ServiceAccountID
	second := storedServiceAccountKey("ci-2", "ci-2", "ci-bot", auth.RoleOperator, time.Now().UTC())
	second.ServiceAccountID = accountID
	data.write(t, second)
	other, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{Name: "other", Role: auth.RoleOperator}, "admin-id")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	svc.serviceAccountStore = &cancelAfterUpdate{ServiceAccountStore: svc.serviceAccountStore, cancel: cancel}
	updated, err := svc.UpdateServiceAccount(ctx, accountID, UpdateServiceAccountInput{
		Name: new("deploy-bot"), Role: new(auth.RoleViewer),
	})
	require.NoError(t, err)
	assert.Equal(t, "deploy-bot", updated.Name)

	for _, id := range []string{first.APIKey.ID, "ci-2"} {
		stored := data.storedKey(t, id)
		assert.Equal(t, auth.RoleViewer, stored.Role, id)
		assert.Equal(t, "deploy-bot", stored.ServiceAccountName, id)
	}
	assert.Equal(t, auth.RoleOperator, data.storedKey(t, other.APIKey.ID).Role)
}

// The account write is the change: a key copy that fails does not fail it,
// and the other keys still get their copies.
func TestUpdateServiceAccountCopyFails(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	newest, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{
		Name: "ci-3", Role: auth.RoleOperator, ServiceAccountName: "ci-bot",
	}, "admin-id")
	require.NoError(t, err)
	accountID := newest.APIKey.ServiceAccountID
	for i, id := range []string{"ci-1", "ci-2"} {
		key := storedServiceAccountKey(id, id, "ci-bot", auth.RoleOperator, time.Now().UTC().Add(time.Duration(i-2)*time.Hour))
		key.ServiceAccountID = accountID
		data.write(t, key)
	}

	svc.apiKeyStore = &failSecondCopy{APIKeyStore: svc.apiKeyStore}
	updated, err := svc.UpdateServiceAccount(ctx, accountID, UpdateServiceAccountInput{Role: new(auth.RoleViewer)})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, updated.Role)

	account, err := data.accounts().GetByID(ctx, accountID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, account.Role)
	assert.Equal(t, auth.RoleViewer, data.storedKey(t, "ci-1").Role)
	assert.Equal(t, auth.RoleOperator, data.storedKey(t, "ci-2").Role, "the failed copy")
	assert.Equal(t, auth.RoleViewer, data.storedKey(t, newest.APIKey.ID).Role)
}

// failSecondCopy fails the second key copy it is asked for.
type failSecondCopy struct {
	auth.APIKeyStore
	copies int
}

func (s *failSecondCopy) CopyServiceAccount(ctx context.Context, id string, account *auth.ServiceAccount) error {
	if s.copies++; s.copies == 2 {
		return errors.New("disk full")
	}
	return s.APIKeyStore.CopyServiceAccount(ctx, id, account)
}

// Check sees the account as stored when the change is written, not as the
// caller read it: a change another process made meanwhile is kept, and a
// refusal stores nothing.
func TestUpdateServiceAccountChecksStoredAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	account, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{Name: "ci-bot", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)

	// Another process promotes and disables the account.
	promoted := *account
	promoted.Role = auth.RoleAdmin
	promoted.Disabled = true
	require.NoError(t, data.accounts().Update(ctx, &promoted))

	refused := errors.New("refused")
	var seen auth.ServiceAccount
	_, err = svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{
		Name: new("renamed"),
		Check: func(before, _ *auth.ServiceAccount) error {
			seen = *before
			if before.Role == auth.RoleAdmin {
				return refused
			}
			return nil
		},
	})
	require.ErrorIs(t, err, refused)
	assert.True(t, seen.Disabled)
	stored, err := data.accounts().GetByID(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, "ci-bot", stored.Name)

	updated, err := svc.UpdateServiceAccount(ctx, account.ID, UpdateServiceAccountInput{Name: new("renamed")})
	require.NoError(t, err)
	assert.True(t, updated.Disabled, "a rename keeps the disable another process wrote")
}

// The list carries each account's keys, oldest first, with the account's
// access, and an account without keys.
func TestListServiceAccounts(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	first, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{
		Name: "ci-1", Role: auth.RoleOperator, ServiceAccountName: "ci-bot",
	}, "admin-id")
	require.NoError(t, err)
	older := storedServiceAccountKey("ci-0", "ci-0", "stale", auth.RoleAdmin, time.Now().UTC().Add(-time.Hour))
	older.ServiceAccountID = first.APIKey.ServiceAccountID
	data.write(t, older)
	_, err = svc.CreateServiceAccount(ctx, CreateServiceAccountInput{Name: "Alpha", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)

	list, err := svc.ListServiceAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "Alpha", list[0].Account.Name)
	assert.Empty(t, list[0].Keys)
	assert.Equal(t, "ci-bot", list[1].Account.Name)
	require.Len(t, list[1].Keys, 2)
	assert.Equal(t, "ci-0", list[1].Keys[0].ID)
	assert.Equal(t, first.APIKey.ID, list[1].Keys[1].ID)
	assert.Equal(t, auth.RoleOperator, list[1].Keys[0].Role, "a key shows its account's access")
	assert.Equal(t, "ci-bot", list[1].Keys[0].ServiceAccountName)
}

// Deleting an account deletes its keys first, so a delete stopped part way
// leaves the account to delete again, and a start does not bring the
// account back.
func TestDeleteServiceAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	first, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{
		Name: "ci-1", Role: auth.RoleOperator, ServiceAccountName: "ci-bot",
	}, "admin-id")
	require.NoError(t, err)
	accountID := first.APIKey.ServiceAccountID
	second := storedServiceAccountKey("ci-2", "ci-2", "ci-bot", auth.RoleOperator, time.Now().UTC())
	second.ServiceAccountID = accountID
	data.write(t, second)
	other, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "other", Role: auth.RoleOperator}, "admin-id")
	require.NoError(t, err)

	failing := &failSecondDelete{APIKeyStore: svc.apiKeyStore}
	svc.apiKeyStore = failing
	require.Error(t, svc.DeleteServiceAccount(ctx, accountID))
	_, err = data.accounts().GetByID(ctx, accountID)
	require.NoError(t, err, "the account stays while a key is left")

	require.NoError(t, svc.DeleteServiceAccount(ctx, accountID))
	assert.Equal(t, []string{other.APIKey.ID}, slices.Collect(maps.Keys(data.records(t, persis.CollectionAPIKeys))))
	require.NoError(t, data.start(t).SyncServiceAccounts(ctx))
	_, err = data.accounts().GetByID(ctx, accountID)
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	assert.ErrorIs(t, svc.DeleteServiceAccount(ctx, accountID), auth.ErrServiceAccountNotFound)
}

// failSecondDelete fails the second key delete it is asked for.
type failSecondDelete struct {
	auth.APIKeyStore
	deletes int
}

func (s *failSecondDelete) Delete(ctx context.Context, id string) error {
	if s.deletes++; s.deletes == 2 {
		return errors.New("disk full")
	}
	return s.APIKeyStore.Delete(ctx, id)
}

// A refused create whose removal fails answers that failure, not the
// refusal, so the caller does not take it for a request that changed
// nothing.
func TestCreateAPIKeyUndoFails(t *testing.T) {
	data := newKeyData()
	svc := data.start(t)
	refused := errors.New("refused")
	svc.serviceAccountStore = &failDelete{ServiceAccountStore: svc.serviceAccountStore}
	_, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{
		Name: "ci-1", Role: auth.RoleViewer,
		Admit: func(context.Context) error { return refused },
	}, "admin-id")
	require.Error(t, err)
	assert.NotErrorIs(t, err, refused)
	assert.Len(t, data.records(t, persis.CollectionServiceAccounts), 1, "the account is left to delete")
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
}

// failDelete fails every account delete.
type failDelete struct {
	auth.ServiceAccountStore
}

func (failDelete) Delete(context.Context, string, func(context.Context, string) error) error {
	return errors.New("disk full")
}

// cancelAfterCreate cancels the request once an account is stored, and
// refuses a delete for a request that went away, as a store on disk does.
type cancelAfterCreate struct {
	auth.ServiceAccountStore
	cancel context.CancelFunc
}

func (s *cancelAfterCreate) CreateMissing(ctx context.Context, accounts []*auth.ServiceAccount) error {
	err := s.ServiceAccountStore.CreateMissing(ctx, accounts)
	s.cancel()
	return err
}

func (s *cancelAfterCreate) Delete(ctx context.Context, id string, deleteKeys func(context.Context, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.ServiceAccountStore.Delete(ctx, id, deleteKeys)
}

// The read paths give a service-account key its account's access, also
// when the key's stored copy is narrower.
func TestGetAPIKeyHasAccountAccess(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	created, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "ci", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)
	account, err := data.accounts().GetByID(ctx, created.APIKey.ServiceAccountID)
	require.NoError(t, err)
	account.Role = auth.RoleAdmin
	account.Name = "renamed"
	require.NoError(t, data.accounts().Update(ctx, account))

	got, err := svc.GetAPIKey(ctx, created.APIKey.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, got.Role)
	assert.Equal(t, "renamed", got.ServiceAccountName)
	list, err := svc.ListAPIKeys(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, auth.RoleAdmin, list[0].Role)

	require.NoError(t, data.accounts().Delete(ctx, account.ID, nil))
	got, err = svc.GetAPIKey(ctx, created.APIKey.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, got.Role, "a key without an account is as stored")
}

// Every key of an account runs as the account, and an account change applies
// to the next request with any of its keys. A key's own copy of the access
// does not count.
func TestValidateAPIKeyRunsAsAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	first, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{
		Name: "ci-1", Role: auth.RoleOperator, ServiceAccountName: "ci-bot",
	}, "admin-id")
	require.NoError(t, err)
	accountID := first.APIKey.ServiceAccountID

	// A second key of the account, whose copy differs from the account.
	second := storedServiceAccountKey("ci-2", "ci-2", "stale", auth.RoleAdmin, time.Now().UTC())
	second.ServiceAccountID = accountID
	data.write(t, second)
	svc = data.start(t)

	for _, secret := range []string{first.FullKey, data.secrets["ci-2"]} {
		key, err := svc.ValidateAPIKey(ctx, secret)
		require.NoError(t, err)
		user, ok := auth.UserForAPIKeyAttribution(key)
		require.True(t, ok)
		assert.Equal(t, accountID, user.ID)
		assert.Equal(t, "ci-bot", user.Username)
		assert.Equal(t, auth.RoleOperator, user.Role)
	}

	account, err := data.accounts().GetByID(ctx, accountID)
	require.NoError(t, err)
	account.Role = auth.RoleViewer
	require.NoError(t, data.accounts().Update(ctx, account))
	for id, secret := range map[string]string{first.APIKey.ID: first.FullKey, "ci-2": data.secrets["ci-2"]} {
		key, err := svc.ValidateAPIKey(ctx, secret)
		require.NoError(t, err)
		assert.Equal(t, id, key.ID, "the key stays the credential")
		assert.Equal(t, auth.RoleViewer, key.Role)
	}
}

// A key of a disabled or missing account fails as an unknown key does.
func TestValidateAPIKeyAccountGone(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	_, unknown := svc.ValidateAPIKey(ctx, "dagu_unknown")
	require.ErrorIs(t, unknown, ErrInvalidAPIKey)

	disabled, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "disabled", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)
	account, err := data.accounts().GetByID(ctx, disabled.APIKey.ServiceAccountID)
	require.NoError(t, err)
	account.Disabled = true
	require.NoError(t, data.accounts().Update(ctx, account))
	_, err = svc.ValidateAPIKey(ctx, disabled.FullKey)
	assert.Equal(t, unknown, err)

	missing, err := svc.CreateAPIKey(ctx, CreateAPIKeyInput{Name: "missing", Role: auth.RoleViewer}, "admin-id")
	require.NoError(t, err)
	require.NoError(t, data.accounts().Delete(ctx, missing.APIKey.ServiceAccountID, nil))
	_, err = svc.ValidateAPIKey(ctx, missing.FullKey)
	assert.Equal(t, unknown, err)
}

func restKeyInput(name string) CreateServiceAccountKeyInput {
	return CreateServiceAccountKeyInput{Name: name, AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST}}
}

// createAccountWithKeys creates an operator account named name with n keys.
func createAccountWithKeys(t *testing.T, svc *Service, name string, n int) *auth.ServiceAccount {
	t.Helper()
	account, err := svc.CreateServiceAccount(context.Background(), CreateServiceAccountInput{
		Name: name, Role: auth.RoleOperator,
	}, "admin-id")
	require.NoError(t, err)
	for i := range n {
		_, err := svc.CreateServiceAccountKey(context.Background(), account.ID,
			restKeyInput(fmt.Sprintf("%s-%d", name, i+1)), "admin-id")
		require.NoError(t, err)
	}
	return account
}

// Keys created on an account run as the account and store a copy of its
// access and name. The account holds at most MaxServiceAccountKeys keys, and
// a refused create or a missing account stores no key.
func TestCreateServiceAccountKey(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	account := createAccountWithKeys(t, svc, "ci-bot", 0)

	first, err := svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput("ci-1"), "admin-id")
	require.NoError(t, err)
	second, err := svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput("ci-2"), "admin-id")
	require.NoError(t, err)
	stored := data.storedKey(t, first.APIKey.ID)
	assert.Equal(t, account.ID, stored.ServiceAccountID)
	assert.Equal(t, "ci-bot", stored.ServiceAccountName)
	assert.Equal(t, auth.RoleOperator, stored.Role)
	assert.Equal(t, []auth.APIKeySurface{auth.APIKeySurfaceREST}, stored.AllowedSurfaces)
	for _, secret := range []string{first.FullKey, second.FullKey} {
		key, err := svc.ValidateAPIKey(ctx, secret)
		require.NoError(t, err)
		user, ok := auth.UserForAPIKeyAttribution(key)
		require.True(t, ok)
		assert.Equal(t, account.ID, user.ID)
	}

	refused := errors.New("refused")
	input := restKeyInput("refused")
	input.Check = func(context.Context, *auth.ServiceAccount) error { return refused }
	_, err = svc.CreateServiceAccountKey(ctx, account.ID, input, "admin-id")
	require.ErrorIs(t, err, refused)
	_, err = svc.CreateServiceAccountKey(ctx, "missing", restKeyInput("orphan"), "admin-id")
	require.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), 2)

	for i := 3; i <= auth.MaxServiceAccountKeys; i++ {
		_, err := svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput(fmt.Sprintf("ci-%d", i)), "admin-id")
		require.NoError(t, err)
	}
	_, err = svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput("ci-over"), "admin-id")
	require.ErrorIs(t, err, auth.ErrServiceAccountKeyLimit)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), auth.MaxServiceAccountKeys)
}

// A change through /api-keys that the key write refuses restores the
// account's access, also when another process added a key to the account
// in between.
func TestUpdateAPIKeyRestoresAfterKeyAdded(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc, other := data.start(t), data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 1)
	createAccountWithKeys(t, svc, "taken", 1)
	keys, err := svc.ServiceAccountKeys(ctx, account)
	require.NoError(t, err)

	svc.apiKeyStore = &beforeKeyUpdate{APIKeyStore: svc.apiKeyStore, hook: func() {
		_, err := other.CreateServiceAccountKey(ctx, account.ID, restKeyInput("late"), "admin-id")
		require.NoError(t, err)
	}}
	admin, takenName := auth.RoleAdmin, "taken-1"
	_, err = svc.UpdateAPIKey(ctx, keys.Keys[0].ID, UpdateAPIKeyInput{Role: &admin, Name: &takenName})
	require.ErrorIs(t, err, auth.ErrAPIKeyAlreadyExists)
	stored, err := svc.GetServiceAccount(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, stored.Role)
}

// beforeKeyUpdate runs hook once, before the first key write.
type beforeKeyUpdate struct {
	auth.APIKeyStore
	hook func()
	done bool
}

func (s *beforeKeyUpdate) Update(ctx context.Context, key *auth.APIKey) error {
	if !s.done {
		s.done = true
		s.hook()
	}
	return s.APIKeyStore.Update(ctx, key)
}

// A refused account create also deletes a key that another process added
// to the account before the refusal.
func TestCreateServiceAccountRefusedDeletesKeys(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc, other := data.start(t), data.start(t)
	refused := errors.New("refused")
	_, err := svc.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: "ci", Role: auth.RoleViewer,
		Admit: func(ctx context.Context) error {
			accounts, err := data.accounts().List(ctx)
			require.NoError(t, err)
			require.Len(t, accounts, 1)
			_, err = other.CreateServiceAccountKey(ctx, accounts[0].ID, restKeyInput("early"), "admin-id")
			require.NoError(t, err)
			return refused
		},
	}, "admin-id")
	require.ErrorIs(t, err, refused)
	assert.Empty(t, data.records(t, persis.CollectionServiceAccounts))
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
}

// A key write that fails after it stored the key, as a failed directory
// sync does, leaves no key behind.
func TestCreateServiceAccountKeyWriteFails(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 0)
	svc.apiKeyStore = &failAfterCreate{APIKeyStore: svc.apiKeyStore}
	_, err := svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput("ci-1"), "admin-id")
	require.Error(t, err)
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
}

// failAfterCreate stores a key and then reports a failure.
type failAfterCreate struct {
	auth.APIKeyStore
}

func (s *failAfterCreate) Create(ctx context.Context, key *auth.APIKey) error {
	if err := s.APIKeyStore.Create(ctx, key); err != nil {
		return err
	}
	return errors.New("sync failed")
}

// A create whose request went away before the key is stored stores no key,
// since no one would receive its secret.
func TestCreateServiceAccountKeyCanceled(t *testing.T) {
	data := newKeyData()
	svc := data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 0)

	ctx, cancel := context.WithCancel(context.Background())
	input := restKeyInput("ci-1")
	input.Check = func(context.Context, *auth.ServiceAccount) error {
		cancel()
		return nil
	}
	_, err := svc.CreateServiceAccountKey(ctx, account.ID, input, "admin-id")
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
}

// Two processes create a key on an account one key below the limit at once.
// The second waits for the first, so the account never exceeds the limit.
func TestCreateServiceAccountKeyRace(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc, other := data.start(t), data.start(t)
	account := createAccountWithKeys(t, svc, "ci", auth.MaxServiceAccountKeys-1)

	var otherErr error
	done := make(chan struct{})
	svc.apiKeyStore = &beforeKeyCreate{APIKeyStore: svc.apiKeyStore, hook: func() {
		go func() {
			defer close(done)
			_, otherErr = other.CreateServiceAccountKey(ctx, account.ID, restKeyInput("other"), "admin-id")
		}()
		select {
		case <-done:
		case <-time.After(100 * time.Millisecond):
		}
	}}
	_, err := svc.CreateServiceAccountKey(ctx, account.ID, restKeyInput("last"), "admin-id")
	require.NoError(t, err)
	<-done
	require.ErrorIs(t, otherErr, auth.ErrServiceAccountKeyLimit)
	assert.Len(t, data.records(t, persis.CollectionAPIKeys), auth.MaxServiceAccountKeys)
}

// beforeKeyCreate runs hook before it stores a key.
type beforeKeyCreate struct {
	auth.APIKeyStore
	hook func()
}

func (s *beforeKeyCreate) Create(ctx context.Context, key *auth.APIKey) error {
	s.hook()
	return s.APIKeyStore.Create(ctx, key)
}

// A key create that starts while its account is being deleted waits for the
// delete and then finds no account, so no key outlives its account.
func TestDeleteServiceAccountHoldsKeyCreate(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc, other := data.start(t), data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 1)

	var createErr error
	svc.apiKeyStore = &hookedAPIKeyStore{APIKeyStore: svc.apiKeyStore, afterList: func() {
		waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, createErr = other.CreateServiceAccountKey(waitCtx, account.ID, restKeyInput("late"), "admin-id")
	}}
	require.NoError(t, svc.DeleteServiceAccount(ctx, account.ID))
	require.ErrorIs(t, createErr, context.DeadlineExceeded)
	assert.Empty(t, data.records(t, persis.CollectionAPIKeys))
	_, err := other.CreateServiceAccountKey(ctx, account.ID, restKeyInput("late"), "admin-id")
	assert.ErrorIs(t, err, auth.ErrServiceAccountNotFound)
}

// Through one key, a change to the access or name of an account that holds
// other keys is refused and changes nothing. Resending current values or
// changing the key's own fields is no such change, and once the account
// holds one key, the change applies to it.
func TestUpdateAPIKeySharedAccount(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc := data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 2)
	keys, err := svc.ServiceAccountKeys(ctx, account)
	require.NoError(t, err)
	first, second := keys.Keys[0], keys.Keys[1]

	viewer, operator := auth.RoleViewer, auth.RoleOperator
	renamed, current, keyName := "renamed", "ci", "ci-first"
	_, err = svc.UpdateAPIKey(ctx, first.ID, UpdateAPIKeyInput{Role: &viewer})
	require.ErrorIs(t, err, auth.ErrServiceAccountHasOtherKeys)
	_, err = svc.UpdateAPIKey(ctx, first.ID, UpdateAPIKeyInput{ServiceAccountName: &renamed})
	require.ErrorIs(t, err, auth.ErrServiceAccountHasOtherKeys)
	stored, err := svc.GetServiceAccount(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, stored.Role)
	assert.Equal(t, "ci", stored.Name)

	updated, err := svc.UpdateAPIKey(ctx, first.ID, UpdateAPIKeyInput{
		Role: &operator, ServiceAccountName: &current, Name: &keyName,
	})
	require.NoError(t, err)
	assert.Equal(t, "ci-first", updated.Name)

	require.NoError(t, svc.DeleteAPIKey(ctx, second.ID))
	_, err = svc.UpdateAPIKey(ctx, first.ID, UpdateAPIKeyInput{Role: &viewer})
	require.NoError(t, err)
	stored, err = svc.GetServiceAccount(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, stored.Role)
}

// Another process adds a key to the account after a change through its
// only key counted the keys. The change is refused, since it would now
// change the new key too.
func TestUpdateAPIKeySharedAccountRace(t *testing.T) {
	ctx := context.Background()
	data := newKeyData()
	svc, other := data.start(t), data.start(t)
	account := createAccountWithKeys(t, svc, "ci", 1)
	keys, err := svc.ServiceAccountKeys(ctx, account)
	require.NoError(t, err)

	added := false
	svc.apiKeyStore = &hookedAPIKeyStore{APIKeyStore: svc.apiKeyStore, afterList: func() {
		if !added {
			added = true
			_, err := other.CreateServiceAccountKey(ctx, account.ID, restKeyInput("late"), "admin-id")
			require.NoError(t, err)
		}
	}}
	viewer := auth.RoleViewer
	_, err = svc.UpdateAPIKey(ctx, keys.Keys[0].ID, UpdateAPIKeyInput{Role: &viewer})
	require.ErrorIs(t, err, auth.ErrServiceAccountHasOtherKeys)
	stored, err := svc.GetServiceAccount(ctx, account.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, stored.Role)
}
