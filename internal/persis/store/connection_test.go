// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// connectionFixture exposes the collections so tests can leave records
// behind as an interrupted write would.
type connectionFixture struct {
	store    *store.ConnectionStore
	apps     persis.Collection
	conns    persis.Collection
	tokens   persis.Collection
	catalogs persis.Collection
}

func newConnectionFixture(t *testing.T) connectionFixture {
	t.Helper()
	backend := testutil.NewMemoryBackend()
	return newConnectionFixtureWith(t, backend, backend.Collection(persis.CollectionConnectionTokens), backend.Lock(persis.CollectionConnections))
}

func newConnectionFixtureWith(
	t *testing.T,
	backend *testutil.MemoryBackend,
	tokens persis.Collection,
	lifecycle persis.Lock,
) connectionFixture {
	t.Helper()
	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	apps := backend.Collection(persis.CollectionOAuthApps)
	conns := backend.Collection(persis.CollectionConnections)
	catalogs := backend.Collection(persis.CollectionConnectionCatalogs)
	s, err := store.NewConnectionStore(
		apps,
		conns,
		tokens,
		catalogs,
		lifecycle,
		enc,
	)
	require.NoError(t, err)
	return connectionFixture{store: s, apps: apps, conns: conns, tokens: tokens, catalogs: catalogs}
}

func newTestApp() *connection.App {
	return &connection.App{
		Name:         "Google",
		Provider:     connection.ProviderGoogle,
		Kind:         connection.AppKindBYO,
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		ClientType:   connection.ClientTypeWeb,
	}
}

func newTestConnection(workspace, name string) *connection.Connection {
	return &connection.Connection{
		Workspace: workspace,
		Name:      name,
		Provider:  connection.ProviderGoogle,
		App:       "app-1",
		Grant:     connection.GrantAuthorizationCode,
		Services:  []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
	}
}

func setRefreshToken(token string) func(*connection.TokenState) error {
	return func(state *connection.TokenState) error {
		state.RefreshToken = token
		state.Status = connection.TokenStatusConnected
		return nil
	}
}

func TestConnectionCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)

	created, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	assert.NotEmpty(t, created.ID)
	assert.Equal(t, connection.HolderLocal, created.Holder)

	got, err := f.store.Get(ctx, created.Key())
	require.NoError(t, err)
	assert.Equal(t, created, got)

	_, err = f.store.Create(ctx, newTestConnection("payments", "mail"))
	assert.ErrorIs(t, err, connection.ErrAlreadyExists)

	state, err := f.store.TokenState(ctx, created)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusPending, state.Status)
}

// A name is unique only in its workspace, and the notification connection,
// which has no workspace, is apart from the global workspace's.
func TestConnectionNameScopedToWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)

	for _, ws := range []string{"payments", "billing", secret.GlobalWorkspace, ""} {
		_, err := f.store.Create(ctx, newTestConnection(ws, "mail"))
		require.NoError(t, err, ws)
	}

	for _, ws := range []string{"payments", secret.GlobalWorkspace, ""} {
		list, err := f.store.List(ctx, ws)
		require.NoError(t, err)
		require.Len(t, list, 1, ws)
		assert.Equal(t, ws, list[0].Workspace)
	}
}

// Workspace names may differ only in case, and each keeps its own
// connections also where record IDs ignore case, as on macOS and Windows.
func TestConnectionWorkspacesDifferingInCase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	backend := testutil.NewMemoryBackend()
	fold := func(name string) persis.Collection { return caseFoldingCollection{backend.Collection(name)} }
	s, err := store.NewConnectionStore(
		fold(persis.CollectionOAuthApps),
		fold(persis.CollectionConnections),
		fold(persis.CollectionConnectionTokens),
		fold(persis.CollectionConnectionCatalogs),
		backend.Lock(persis.CollectionConnections),
		enc,
	)
	require.NoError(t, err)

	lower, err := s.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	upper, err := s.Create(ctx, newTestConnection("Payments", "mail"))
	require.NoError(t, err)
	_, err = s.UpdateTokenState(ctx, lower, setRefreshToken("lower-refresh"))
	require.NoError(t, err)

	got, err := s.Get(ctx, upper.Key())
	require.NoError(t, err)
	assert.Equal(t, upper.ID, got.ID)
	state, err := s.TokenState(ctx, upper)
	require.NoError(t, err)
	assert.Empty(t, state.RefreshToken)

	require.NoError(t, s.Delete(ctx, upper.Key()))
	state, err = s.TokenState(ctx, lower)
	require.NoError(t, err)
	assert.Equal(t, "lower-refresh", state.RefreshToken)
}

// caseFoldingCollection keys records by their lowercased ID, as a file
// system that ignores case does.
type caseFoldingCollection struct {
	persis.Collection
}

func foldRecord(rec *persis.Record) *persis.Record {
	folded := *rec
	folded.ID = strings.ToLower(rec.ID)
	return &folded
}

func (c caseFoldingCollection) Get(ctx context.Context, id string) (*persis.Record, error) {
	return c.Collection.Get(ctx, strings.ToLower(id))
}

func (c caseFoldingCollection) Put(ctx context.Context, rec *persis.Record) error {
	return c.Collection.Put(ctx, foldRecord(rec))
}

func (c caseFoldingCollection) Create(ctx context.Context, rec *persis.Record) error {
	return c.Collection.Create(ctx, foldRecord(rec))
}

func (c caseFoldingCollection) Delete(ctx context.Context, id string) error {
	return c.Collection.Delete(ctx, strings.ToLower(id))
}

func (c caseFoldingCollection) CompareAndDelete(ctx context.Context, expected *persis.Record) error {
	return c.Collection.CompareAndDelete(ctx, foldRecord(expected))
}

func (c caseFoldingCollection) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	return c.Collection.CompareAndSwap(ctx, strings.ToLower(id), expected, next)
}

func (c caseFoldingCollection) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	q.Prefix = strings.ToLower(q.Prefix)
	return c.Collection.List(ctx, q)
}

func TestConnectionCreateRefusesCloudHolder(t *testing.T) {
	t.Parallel()
	f := newConnectionFixture(t)
	conn := newTestConnection("payments", "mail")
	conn.Holder = connection.HolderCloud

	_, err := f.store.Create(context.Background(), conn)
	assert.ErrorIs(t, err, connection.ErrReserved)
}

// Token state and catalogs left under a key, as by a delete that stopped
// partway, never reach a new connection with that key.
func TestConnectionCreateReplacesLeftState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	old, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, old, setRefreshToken("old-refresh"))
	require.NoError(t, err)
	_, err = f.store.SaveCatalog(ctx, old, &connection.Catalog{Service: "gmail"})
	require.NoError(t, err)
	require.NoError(t, f.conns.Delete(ctx, "payments/mail"))

	created, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)

	state, err := f.store.TokenState(ctx, created)
	require.NoError(t, err)
	assert.Empty(t, state.RefreshToken)
	assert.Equal(t, connection.TokenStatusPending, state.Status)
	_, err = f.store.Catalog(ctx, created, "gmail")
	assert.ErrorIs(t, err, connection.ErrCatalogNotFound)
}

// A writer that read a connection before it was removed and created again
// under the same name can neither read nor write the new connection's token
// state or catalogs.
func TestStaleConnectionCannotReachReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	old, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.NoError(t, f.store.Delete(ctx, old.Key()))
	created, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, created, setRefreshToken("new-refresh"))
	require.NoError(t, err)
	_, err = f.store.SaveCatalog(ctx, created, &connection.Catalog{Service: "gmail"})
	require.NoError(t, err)

	_, err = f.store.UpdateTokenState(ctx, old, setRefreshToken("old-refresh"))
	assert.ErrorIs(t, err, connection.ErrNotFound)
	stale, err := f.store.TokenState(ctx, old)
	require.NoError(t, err)
	assert.Empty(t, stale.RefreshToken)
	_, err = f.store.Catalog(ctx, old, "gmail")
	assert.ErrorIs(t, err, connection.ErrCatalogNotFound)
	_, err = f.store.SaveCatalog(ctx, old, &connection.Catalog{Service: "gmail"})
	assert.ErrorIs(t, err, connection.ErrNotFound)

	state, err := f.store.TokenState(ctx, created)
	require.NoError(t, err)
	assert.Equal(t, "new-refresh", state.RefreshToken)
}

// DeleteConnection removes only the connection it is given, not one
// created since under the same key.
func TestDeleteConnectionKeepsReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	old, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.NoError(t, f.store.Delete(ctx, old.Key()))
	created, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)

	require.NoError(t, f.store.DeleteConnection(ctx, old))
	kept, err := f.store.Get(ctx, created.Key())
	require.NoError(t, err)
	assert.Equal(t, created.ID, kept.ID)
	require.NoError(t, f.store.DeleteConnection(ctx, created))
	_, err = f.store.Get(ctx, created.Key())
	require.ErrorIs(t, err, connection.ErrNotFound)
}

// A model catalog reads back as saved, only for the connection that saved
// it, and goes with that connection's delete. A catalog read with a
// credential that was replaced since is not saved.
func TestModelCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	newConn := func() *connection.Connection {
		conn, err := f.store.Create(ctx, &connection.Connection{
			Workspace: "ops", Name: "main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
			Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
			}},
		})
		require.NoError(t, err)
		return conn
	}
	conn := newConn()
	_, err := f.store.ModelCatalog(ctx, conn)
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)
	noLock := func() error { return nil }

	saved := &connection.ModelCatalog{
		Models:      []connection.Model{{ID: "claude-a", DisplayName: "Claude A", Efforts: []string{"low", "high"}}, {ID: "claude-b"}},
		Truncated:   true,
		RefreshedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Error:       "the provider answered 429 Too Many Requests",
		ErrorAt:     time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
	}
	require.NoError(t, f.store.SaveModelCatalog(ctx, conn, saved, noLock))
	got, err := f.store.ModelCatalog(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, saved, got)

	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Generation++
		return nil
	})
	require.NoError(t, err)
	stale := *saved
	stale.Models = nil
	require.ErrorIs(t, f.store.SaveModelCatalog(ctx, conn, &stale, noLock), connection.ErrStaleCatalog)
	got, err = f.store.ModelCatalog(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, saved, got, "a stale read keeps the stored catalog")
	lost := errors.New("lock lost")
	stale.Generation = saved.Generation + 1
	require.ErrorIs(t, f.store.SaveModelCatalog(ctx, conn, &stale, func() error { return lost }), lost)
	got, err = f.store.ModelCatalog(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, saved, got, "a writer that lost its lock writes nothing")

	require.NoError(t, f.store.Delete(ctx, conn.Key()))
	left, err := f.catalogs.List(ctx, persis.ListQuery{})
	require.NoError(t, err)
	assert.Empty(t, left.Records)
	replaced := newConn()
	_, err = f.store.ModelCatalog(ctx, replaced)
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)
	require.ErrorIs(t, f.store.SaveModelCatalog(ctx, conn, saved, noLock), connection.ErrNotFound, "a removed connection saves no catalog")
}

// Only Create writes token state, so a write that finds none, as one that
// lands while Delete runs does, fails instead of bringing tokens back.
func TestUpdateTokenStateNeverCreatesState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.NoError(t, f.tokens.Delete(ctx, "payments/mail"))

	_, err = f.store.UpdateTokenState(ctx, conn, setRefreshToken("refresh"))
	assert.ErrorIs(t, err, connection.ErrNotFound)
	state, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Empty(t, state.RefreshToken)
}

func TestUpdateTokenStateRefusesRemovedConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.NoError(t, f.store.Delete(ctx, conn.Key()))

	_, err = f.store.UpdateTokenState(ctx, conn, setRefreshToken("refresh"))
	assert.ErrorIs(t, err, connection.ErrNotFound)
	_, err = f.store.Get(ctx, conn.Key())
	assert.ErrorIs(t, err, connection.ErrNotFound)
}

// A connection whose token state cannot be read is still deleted, with
// that state, so a broken connection can always be removed.
func TestDeleteUnreadableTokenState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.NoError(t, f.tokens.Put(ctx, &persis.Record{ID: "payments/mail", Data: []byte(`{"connection_id": 7}`)}))

	require.NoError(t, f.store.Delete(ctx, conn.Key()))
	_, err = f.store.Get(ctx, conn.Key())
	assert.ErrorIs(t, err, connection.ErrNotFound)
	_, err = f.tokens.Get(ctx, "payments/mail")
	assert.ErrorIs(t, err, persis.ErrNotFound)
}

// A delete that starts while Create writes the token state waits for it and
// then removes that state, so no later token write for the removed
// connection succeeds.
func TestDeleteWaitsForCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	tokens := &claimingCollection{Collection: backend.Collection(persis.CollectionConnectionTokens)}
	lock := &enteringLock{Lock: backend.Lock(persis.CollectionConnections), entered: make(chan struct{})}
	f := newConnectionFixtureWith(t, backend, tokens, lock)
	deleted := make(chan error, 1)
	finishedEarly := false
	tokens.during = func() {
		lock.armed.Store(true)
		go func() { deleted <- f.store.Delete(ctx, connection.Key{Workspace: "payments", Name: "mail"}) }()
		// Create holds the lock here, so a Delete that asks for it cannot
		// finish until Create does.
		select {
		case <-deleted:
			finishedEarly = true
		case <-lock.entered:
		}
	}
	tokens.armed.Store(true)

	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	require.False(t, finishedEarly, "Delete finished while Create was writing token state")
	require.Equal(t, int32(1), lock.holdersAtEntry.Load(), "Create did not hold the lock while writing token state")
	require.NoError(t, <-deleted)

	_, err = f.store.UpdateTokenState(ctx, conn, setRefreshToken("refresh"))
	assert.ErrorIs(t, err, connection.ErrNotFound)
}

// enteringLock, once armed, closes entered when the next caller asks for
// the lock, before it waits for it, and records how many callers held the
// lock at that moment.
type enteringLock struct {
	persis.Lock
	armed          atomic.Bool
	holders        atomic.Int32
	holdersAtEntry atomic.Int32
	entered        chan struct{}
}

func (l *enteringLock) Do(ctx context.Context, fn func(held func() error) error) error {
	if l.armed.CompareAndSwap(true, false) {
		l.holdersAtEntry.Store(l.holders.Load())
		close(l.entered)
	}
	return l.Lock.Do(ctx, func(held func() error) error {
		l.holders.Add(1)
		defer l.holders.Add(-1)
		return fn(held)
	})
}

// Concurrent writers each see the previous writer's result, so none is lost.
func TestUpdateTokenStateConcurrentWriters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)

	const writers = 8
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			_, err := f.store.UpdateTokenState(ctx, conn, func(state *connection.TokenState) error {
				state.Generation++
				return nil
			})
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	state, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, int64(writers), state.Generation)
}

func TestTokenStateRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)
	expiry := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	want, err := f.store.UpdateTokenState(ctx, conn, func(state *connection.TokenState) error {
		state.Tokens = connection.Tokens{
			Account:       "user@example.com",
			AccountID:     "sub-1",
			RefreshToken:  "refresh",
			AccessTokens:  map[string]connection.AccessToken{"graph": {Token: "access", ExpiresAt: expiry, IssuedAt: expiry.Add(-time.Hour)}},
			GrantedScopes: []string{"openid"},
		}
		state.RefreshErrors = map[string]connection.RefreshError{"outlook": {Reason: "status 503", Failures: 2}}
		state.ConfirmedSession = "session-0"
		state.Session = &connection.Session{
			ID:     "session-1",
			Phase:  connection.SessionPhaseConfirm,
			Tokens: connection.Tokens{RefreshToken: "session-refresh"},
			Probes: []connection.Probe{{Service: "gmail"}, {Service: "drive", Error: "status 403"}},
		}
		return nil
	})
	require.NoError(t, err)

	got, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// A model connection's record keeps its preset, origins, auth forms, and
// allowed models; its key and full base URLs are stored only encrypted.
func TestModelConnectionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	const (
		key     = "sk-or-key-marker"
		baseURL = "https://openrouter.ai/api/v1/path-marker"
	)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "router", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{
			Preset: "openrouter",
			Protocols: map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolOpenAIChat: {Origin: "https://openrouter.ai", Auth: connection.AuthBearer},
			},
			AllowedModels: []string{"anthropic/claude-sonnet-4.6"},
		},
	})
	require.NoError(t, err)
	got, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, conn, got)

	want, err := f.store.UpdateTokenState(ctx, conn, func(state *connection.TokenState) error {
		state.Status = connection.TokenStatusConnected
		state.ModelCredential = &connection.ModelCredential{
			Key:          key,
			Endpoints:    map[connection.Protocol]connection.ModelEndpoint{connection.ProtocolOpenAIChat: {BaseURL: baseURL, Auth: connection.AuthBearer}},
			KeyUpdatedAt: time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC),
		}
		return nil
	})
	require.NoError(t, err)
	state, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, want, state)

	for _, col := range []persis.Collection{f.conns, f.tokens} {
		rec, err := col.Get(ctx, "ops/router")
		require.NoError(t, err)
		assert.NotContains(t, string(rec.Data), "key-marker")
		assert.NotContains(t, string(rec.Data), "path-marker")
	}
}

// A static mcp connection's values and the path and query of its resource
// are stored only encrypted.
func TestStaticConnectionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: "https://docs.example.com",
	})
	require.NoError(t, err)

	want, err := f.store.UpdateTokenState(ctx, conn, func(state *connection.TokenState) error {
		state.Status = connection.TokenStatusConnected
		state.StaticCredential = &connection.StaticCredential{
			Resource:  "https://docs.example.com/path-marker?q=query-marker",
			Token:     "token-marker",
			Headers:   map[string]string{"x-api-key": "header-marker"},
			UpdatedAt: time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC),
		}
		return nil
	})
	require.NoError(t, err)
	state, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, want, state)

	for _, col := range []persis.Collection{f.conns, f.tokens} {
		rec, err := col.Get(ctx, "ops/docs")
		require.NoError(t, err)
		for _, marker := range []string{"path-marker", "query-marker", "token-marker", "header-marker", "x-api-key"} {
			assert.NotContains(t, string(rec.Data), marker)
		}
	}
}

// An identity connection keeps its settings in its record and has no token
// state: it reads as connected, takes no write, and drops any state left
// under its key.
func TestIdentityConnectionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	old, err := f.store.Create(ctx, newTestConnection("ops", "backup-s3"))
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, old, setRefreshToken("old-refresh"))
	require.NoError(t, err)
	require.NoError(t, f.conns.Delete(ctx, "ops/backup-s3"))

	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "backup-s3", Provider: connection.ProviderVault, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{
			Provider: ir.IdentityProviderVault,
			Vault:    &ir.VaultIdentity{Address: "https://vault.example:8200", Role: "etl", Namespace: "admin"},
			Scope:    ir.IdentityScopeNamespace, Audience: "vault",
		},
	})
	require.NoError(t, err)
	got, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, conn, got)

	_, err = f.tokens.Get(ctx, "ops/backup-s3")
	require.ErrorIs(t, err, persis.ErrNotFound)
	state, err := f.store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, &connection.TokenState{ConnectionID: conn.ID, Status: connection.TokenStatusConnected}, state)
	_, err = f.store.UpdateTokenState(ctx, conn, setRefreshToken("new-refresh"))
	require.ErrorIs(t, err, connection.ErrNotFound)

	require.NoError(t, f.store.Delete(ctx, conn.Key()))
	_, err = f.store.Get(ctx, conn.Key())
	assert.ErrorIs(t, err, connection.ErrNotFound)
}

func TestConnectionUpdateKeepsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)

	updated, err := f.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		c.Scopes = []string{"extra"}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"extra"}, updated.Scopes)

	_, err = f.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		c.Name = "other"
		return nil
	})
	assert.ErrorIs(t, err, connection.ErrInvalid)
}

// An earlier build could store an app and a connection of the provider
// microsoft, with a tenant, a service account client, the service_account
// grant, and a subject, which this build does not have. The store still
// reads and deletes them, and refuses to write them back.
func TestRecordsOfRemovedValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	app, err := f.store.CreateApp(ctx, newTestApp())
	require.NoError(t, err)
	conn := newTestConnection("payments", "mail")
	conn.App = app.ID
	conn, err = f.store.Create(ctx, conn)
	require.NoError(t, err)
	rewrite := func(col persis.Collection, id string, fields map[string]any) {
		t.Helper()
		rec, err := col.Get(ctx, id)
		require.NoError(t, err)
		var stored map[string]any
		require.NoError(t, json.Unmarshal(rec.Data, &stored))
		maps.Copy(stored, fields)
		rec.Data, err = json.Marshal(stored)
		require.NoError(t, err)
		require.NoError(t, col.Put(ctx, rec))
	}
	rewrite(f.apps, app.ID, map[string]any{"provider": "microsoft", "tenant": "contoso", "client_type": "service_account"})
	rewrite(f.conns, "payments/mail", map[string]any{"provider": "microsoft", "grant": "service_account", "subject": "ops@example.com"})

	gotApp, err := f.store.GetApp(ctx, app.ID)
	require.NoError(t, err)
	assert.Equal(t, connection.Provider("microsoft"), gotApp.Provider)
	assert.Equal(t, connection.ClientType("service_account"), gotApp.ClientType)
	apps, err := f.store.ListApps(ctx)
	require.NoError(t, err)
	assert.Len(t, apps, 1)
	_, err = f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.Name = "renamed"
		return nil
	})
	assert.ErrorIs(t, err, connection.ErrInvalid)

	gotConn, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, connection.Provider("microsoft"), gotConn.Provider)
	assert.Equal(t, connection.Grant("service_account"), gotConn.Grant)
	conns, err := f.store.List(ctx, "payments")
	require.NoError(t, err)
	assert.Len(t, conns, 1)
	_, err = f.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		c.AllowTokenExport = true
		return nil
	})
	assert.ErrorIs(t, err, connection.ErrInvalid)

	require.NoError(t, f.store.Delete(ctx, conn.Key()))
	_, err = f.store.Get(ctx, conn.Key())
	assert.ErrorIs(t, err, connection.ErrNotFound)
	require.NoError(t, f.store.DeleteApp(ctx, app.ID))
	_, err = f.store.GetApp(ctx, app.ID)
	assert.ErrorIs(t, err, connection.ErrAppNotFound)
}

func TestAppCreateRefusesHostedKind(t *testing.T) {
	t.Parallel()
	f := newConnectionFixture(t)
	app := newTestApp()
	app.Kind = connection.AppKindHosted

	_, err := f.store.CreateApp(context.Background(), app)
	assert.ErrorIs(t, err, connection.ErrReserved)
}

// The broker marks a rejected client invalid, and an admin's new secret
// makes it usable again.
func TestAppUpdateResetsStatusOnNewSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	app, err := f.store.CreateApp(ctx, newTestApp())
	require.NoError(t, err)
	assert.Equal(t, connection.AppStatusOK, app.Status)

	_, err = f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.Status, a.StatusReason = connection.AppStatusInvalid, "invalid_client"
		return nil
	})
	require.NoError(t, err)

	updated, err := f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.ClientSecret = "new-secret"
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, connection.AppStatusOK, updated.Status)
	assert.Empty(t, updated.StatusReason)

	got, err := f.store.GetApp(ctx, app.ID)
	require.NoError(t, err)
	assert.Equal(t, updated, got)
}

func TestSaveCatalogHashesTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	conn, err := f.store.Create(ctx, newTestConnection("payments", "mail"))
	require.NoError(t, err)

	hashOf := func(description, schema string) string {
		t.Helper()
		saved, err := f.store.SaveCatalog(ctx, conn, &connection.Catalog{
			Service: "gmail",
			Tools:   []connection.Tool{{Name: "search", Description: description, InputSchema: json.RawMessage(schema)}},
		})
		require.NoError(t, err)
		catalog, err := f.store.Catalog(ctx, conn, "gmail")
		require.NoError(t, err)
		assert.Equal(t, saved, catalog)
		require.Len(t, catalog.Tools, 1)
		return catalog.Tools[0].Hash
	}

	original := hashOf("Search mail", `{"type":"object","required":["q"]}`)
	assert.NotEmpty(t, original)
	assert.Equal(t, original, hashOf("Search mail", `{ "type": "object", "required": ["q"] }`))
	assert.Equal(t, original, hashOf("Search mail", `{"required":["q"],"type":"object"}`))
	assert.NotEqual(t, original, hashOf("Search and delete mail", `{"type":"object","required":["q"]}`))
}

// A namespace's store names each record by the connection's name and owns
// every connection it holds, so the records that a workspace's store wrote
// keep working, tokens and catalogs included, once a move names them by
// the connection's name alone. A key of another owner is not found there.
func TestNamespaceConnectionStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v2 := newConnectionFixture(t)
	moved, err := v2.store.Create(ctx, newTestConnection("ops", "mail"))
	require.NoError(t, err)
	_, err = v2.store.UpdateTokenState(ctx, moved, setRefreshToken("rt-1"))
	require.NoError(t, err)
	_, err = v2.store.SaveCatalog(ctx, moved, &connection.Catalog{Service: "gmail", Tools: []connection.Tool{{Name: "search"}}})
	require.NoError(t, err)

	backend := testutil.NewMemoryBackend()
	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	conns := backend.Collection(persis.CollectionConnections)
	tokens := backend.Collection(persis.CollectionConnectionTokens)
	catalogs := backend.Collection(persis.CollectionConnectionCatalogs)
	namespace, err := store.NewNamespaceConnectionStore("Ops", backend.Collection(persis.CollectionOAuthApps),
		conns, tokens, catalogs, backend.Lock(persis.CollectionConnections), enc)
	require.NoError(t, err)
	for _, m := range []struct {
		from, to persis.Collection
		id       string
	}{{v2.conns, conns, "mail"}, {v2.tokens, tokens, "mail"}, {v2.catalogs, catalogs, "mail/gmail"}} {
		rec, err := m.from.Get(ctx, "ops/"+m.id)
		require.NoError(t, err)
		require.NoError(t, m.to.Put(ctx, &persis.Record{ID: m.id, Data: rec.Data, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}))
	}

	got, err := namespace.Get(ctx, connection.Key{Workspace: "Ops", Name: "mail"})
	require.NoError(t, err)
	assert.Equal(t, moved.ID, got.ID)
	assert.Equal(t, "Ops", got.Workspace)
	state, err := namespace.TokenState(ctx, got)
	require.NoError(t, err)
	assert.Equal(t, "rt-1", state.RefreshToken)
	_, err = namespace.Catalog(ctx, got, "gmail")
	require.NoError(t, err)
	list, err := namespace.List(ctx, "Ops")
	require.NoError(t, err)
	assert.Len(t, list, 1)

	_, err = namespace.Get(ctx, connection.Key{Workspace: "ops", Name: "mail"})
	require.ErrorIs(t, err, connection.ErrNotFound)
	_, err = namespace.Create(ctx, newTestConnection("billing", "calendar"))
	require.ErrorIs(t, err, connection.ErrInvalid)

	created, err := namespace.Create(ctx, newTestConnection("Ops", "calendar"))
	require.NoError(t, err)
	_, err = conns.Get(ctx, "calendar")
	require.NoError(t, err, "the record is named by the connection's name")
	require.NoError(t, namespace.Delete(ctx, created.Key()))
}

func newSharedKey(key string, at time.Time) *connection.App {
	return &connection.App{
		Name: "openai-team", Provider: connection.ProviderModel,
		Model: &connection.ModelSettings{Preset: "openai", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIResponses: {Origin: "https://api.openai.com", Auth: connection.AuthBearer},
		}},
		ModelCredential: &connection.ModelCredential{
			Key:          key,
			Endpoints:    map[connection.Protocol]connection.ModelEndpoint{connection.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1/path-marker", Auth: connection.AuthBearer}},
			KeyUpdatedAt: at,
		},
	}
}

// A connection on a shared key stores only its allowed models, and reads
// the key's preset, protocols, and status from the key as it stands.
func TestSharedKeyConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	setAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	app, err := f.store.CreateApp(ctx, newSharedKey("sk-key-marker", setAt))
	require.NoError(t, err)
	rec, err := f.apps.Get(ctx, app.ID)
	require.NoError(t, err)
	assert.NotContains(t, string(rec.Data), "key-marker")
	assert.NotContains(t, string(rec.Data), "path-marker")
	got, err := f.store.GetApp(ctx, app.ID)
	require.NoError(t, err)
	assert.Equal(t, app, got)

	conn := &connection.Connection{Workspace: "ops", Name: app.Name, Provider: connection.ProviderModel, App: app.ID, Grant: connection.GrantAPIKey}
	conn.UseSharedKey(app)
	conn.Model.AllowedModels = []string{"gpt-5"}
	created, err := f.store.Create(ctx, conn)
	require.NoError(t, err)
	rec, err = f.conns.Get(ctx, "ops/openai-team")
	require.NoError(t, err)
	assert.NotContains(t, string(rec.Data), "api.openai.com", "the record leaves the key's settings to the key")

	_, err = f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.Status, a.StatusReason = connection.AppStatusInvalid, "the provider rejected the key (401)"
		return nil
	})
	require.NoError(t, err)
	read, err := f.store.Get(ctx, created.Key())
	require.NoError(t, err)
	assert.Equal(t, "openai", read.Model.Preset)
	assert.Equal(t, app.Model.Protocols, read.Model.Protocols)
	assert.Equal(t, []string{"gpt-5"}, read.Model.AllowedModels)
	assert.Equal(t, &connection.SharedKey{
		Name: app.Name, Status: connection.AppStatusInvalid, StatusReason: "the provider rejected the key (401)", KeyUpdatedAt: setAt,
	}, read.Model.SharedKey)
	listed, err := f.store.List(ctx, "ops")
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, read.Model, listed[0].Model)
}

// A change of a shared key's credential names a new generation, and a new
// key ends a rejection. A status change keeps the generation.
func TestSharedKeyUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	setAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	app, err := f.store.CreateApp(ctx, newSharedKey("sk-old", setAt))
	require.NoError(t, err)
	invalid, err := f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.Status = connection.AppStatusInvalid
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, app.Generation, invalid.Generation)

	rotated, err := f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.ModelCredential.Key, a.ModelCredential.KeyUpdatedAt = "sk-new", setAt.Add(time.Hour)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, app.Generation+1, rotated.Generation)
	assert.Equal(t, connection.AppStatusOK, rotated.Status)
}

// A shared key's connections share the key's one catalog, which a save
// writes only with the key's current generation and which goes with the key.
func TestSharedKeyCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	app, err := f.store.CreateApp(ctx, newSharedKey("sk-key", time.Now().UTC()))
	require.NoError(t, err)
	onKey := func(ws string) *connection.Connection {
		conn := &connection.Connection{Workspace: ws, Name: app.Name, Provider: connection.ProviderModel, App: app.ID, Grant: connection.GrantAPIKey}
		conn.UseSharedKey(app)
		created, err := f.store.Create(ctx, conn)
		require.NoError(t, err)
		return created
	}
	ops, dev := onKey("ops"), onKey("dev")
	noLock := func() error { return nil }

	saved := &connection.ModelCatalog{Models: []connection.Model{{ID: "gpt-5"}}, RefreshedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Generation: app.Generation}
	require.NoError(t, f.store.SaveModelCatalog(ctx, connection.SharedKeyConnection(app), saved, noLock))
	for _, conn := range []*connection.Connection{ops, dev} {
		got, err := f.store.ModelCatalog(ctx, conn)
		require.NoError(t, err)
		assert.Equal(t, saved, got)
	}
	require.NoError(t, f.store.Delete(ctx, ops.Key()))
	got, err := f.store.ModelCatalog(ctx, dev)
	require.NoError(t, err)
	assert.Equal(t, saved, got, "removing one connection keeps the key's catalog")

	_, err = f.store.UpdateApp(ctx, app.ID, func(a *connection.App) error {
		a.ModelCredential.Key = "sk-rotated"
		return nil
	})
	require.NoError(t, err)
	require.ErrorIs(t, f.store.SaveModelCatalog(ctx, dev, saved, noLock), connection.ErrStaleCatalog)

	require.NoError(t, f.store.Delete(ctx, dev.Key()))
	require.NoError(t, f.store.DeleteApp(ctx, app.ID))
	left, err := f.catalogs.List(ctx, persis.ListQuery{})
	require.NoError(t, err)
	assert.Empty(t, left.Records)
}

// While namespaces are off, a share creates a connected connection on the
// key in each workspace, and refuses all namespaces and a workspace with a
// connection of the key's name. A key in use cannot be deleted, and the
// delete of an unused one takes its catalog.
func TestShareApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	app, err := f.store.CreateApp(ctx, newSharedKey("sk-key", time.Now().UTC()))
	require.NoError(t, err)

	_, err = f.store.ShareApp(ctx, app.ID, nil, true)
	require.ErrorIs(t, err, connection.ErrInvalid)
	created, err := f.store.ShareApp(ctx, app.ID, []string{"ops", "dev"}, false)
	require.NoError(t, err)
	require.Len(t, created, 2)
	state, err := f.store.TokenState(ctx, created[0])
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusConnected, state.Status)
	_, err = f.store.ShareApp(ctx, app.ID, []string{"qa", "dev"}, false)
	conflict, ok := errors.AsType[*connection.ShareConflictError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, []string{"dev"}, conflict.Owners)
	_, err = f.store.Get(ctx, connection.Key{Workspace: "qa", Name: app.Name})
	require.ErrorIs(t, err, connection.ErrNotFound, "a refused share creates nothing")
	owners, all, err := f.store.SharedKeyOwners(ctx, app.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"dev", "ops"}, owners)
	assert.False(t, all)

	require.ErrorIs(t, f.store.DeleteApp(ctx, app.ID), connection.ErrAppInUse)
	require.NoError(t, f.store.SaveModelCatalog(ctx, connection.SharedKeyConnection(app), &connection.ModelCatalog{Models: []connection.Model{}}, func() error { return nil }))
	for _, conn := range created {
		require.NoError(t, f.store.Delete(ctx, conn.Key()))
	}
	require.NoError(t, f.store.DeleteApp(ctx, app.ID))
	left, err := f.catalogs.List(ctx, persis.ListQuery{})
	require.NoError(t, err)
	assert.Empty(t, left.Records)
	_, err = f.store.ShareApp(ctx, app.ID, []string{"ops"}, false)
	require.ErrorIs(t, err, connection.ErrAppNotFound)
}

// Each namespace gets one connection per key shared with all namespaces, named
// after the key, so two such keys never share a name.
func TestSharedWithAllName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConnectionFixture(t)
	setAll := func(name string) func(*connection.App) error {
		return func(a *connection.App) error {
			a.Name, a.SharedWithAll = name, true
			return nil
		}
	}
	first, err := f.store.CreateApp(ctx, newSharedKey("sk-1", time.Now().UTC()))
	require.NoError(t, err)
	_, err = f.store.UpdateApp(ctx, first.ID, setAll("team"))
	require.NoError(t, err)
	second, err := f.store.CreateApp(ctx, newSharedKey("sk-2", time.Now().UTC()))
	require.NoError(t, err)

	_, err = f.store.UpdateApp(ctx, second.ID, setAll("team"))
	require.ErrorIs(t, err, connection.ErrInvalid, "enabling share with all")
	_, err = f.store.UpdateApp(ctx, second.ID, setAll("other"))
	require.NoError(t, err)
	_, err = f.store.UpdateApp(ctx, second.ID, setAll("team"))
	require.ErrorIs(t, err, connection.ErrInvalid, "renaming a key shared with all")
	_, err = f.store.UpdateApp(ctx, first.ID, setAll("team"))
	require.NoError(t, err, "a key keeps its own name")
}
