// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const (
	gatewayToken = "oauth-secret-token"
	// gatewayPath is the path of the OAuth server's URL, whose segment is a
	// secret too.
	gatewayPath = "/mcp/path-secret-value"
	// gatewayService is the gateway's own catalog of an OAuth connection.
	gatewayService = "mcp-gateway"
)

// The gateway lists an OAuth connection with its token, only at its URL,
// removes the token and the URL's path from the catalog, and saves it as its
// own catalog, bound to the credential generation. The catalog that other
// readers share, such as one that a check after consent saved, is neither
// read nor replaced.
func TestGatewayCatalog(t *testing.T) {
	t.Parallel()
	f := newGatewayFixture(t, listPages(
		`{"name":"search","description":"Searches with oauth-secret-token at path-secret-value."}`))
	probed := f.saveShared(t)

	catalog, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, int64(1), catalog.Generation)
	assert.Equal(t, []string{"search"}, toolNames(catalog.Tools))
	assert.Equal(t, "Searches with ******* at *******.", catalog.Tools[0].Description)
	assert.Equal(t, []string{gatewayPath, gatewayPath, gatewayPath}, f.srv.requests())

	stored, err := f.store.Catalog(testCtx(t), f.docs, gatewayService)
	require.NoError(t, err)
	assert.Equal(t, catalog, stored)
	shared, err := f.store.Catalog(testCtx(t), f.docs, staticService)
	require.NoError(t, err)
	assert.Equal(t, probed, shared)
}

// A reconnect to another account replaces the token and the generation.
// The gateway catalog of the old generation then reads as missing, and the
// next listing sends the new token, so the old account's tools never get
// the new generation, also for a reader that listed with the old token.
func TestGatewayCatalogAfterReconnect(t *testing.T) {
	t.Parallel()
	const newToken = "other-account-token"
	f := newGatewayFixture(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string) {
		tool := `{"name":"first_account"}`
		if r.Header.Get("Authorization") == "Bearer "+newToken {
			tool = `{"name":"second_account"}`
		}
		listPages(tool)(w, r, id, cursor)
	})
	r := f.gatewayReader(t)

	first, err := r.GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, []string{"first_account"}, toolNames(first.Tools))
	_, err = f.store.UpdateTokenState(testCtx(t), f.docs, func(st *connection.TokenState) error {
		st.Generation++
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: newToken, ExpiresAt: time.Now().Add(time.Hour)}}
		return nil
	})
	require.NoError(t, err)

	listed, err := r.GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, int64(2), listed.Generation)
	assert.Equal(t, []string{"second_account"}, toolNames(listed.Tools))
}

// The account recorded for a run is that of the pinned credential
// generation, with the connection's token and the secret part of its URL
// masked. After a reconnect to another account, the old generation fails
// with connection_changed, and the new one reads the new account, so a
// later attempt never records the old account.
func TestGatewayAccount(t *testing.T) {
	t.Parallel()
	f := newGatewayFixtureAt(t, listPages(`{"name":"search"}`), "https://auth.example.com/token", func(st *connection.TokenState) {
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: gatewayToken, ExpiresAt: time.Now().Add(time.Hour)}}
		st.RefreshToken = "oauth-refresh-secret"
		st.Account = "ops oauth-secret-token oauth-refresh-secret path-secret-value"
	})
	r := f.gatewayReader(t)

	account, err := r.Account(testCtx(t), f.docs, 1)
	require.NoError(t, err)
	assert.Equal(t, "ops ******* ******* *******", account)

	_, err = f.store.UpdateTokenState(testCtx(t), f.docs, func(st *connection.TokenState) error {
		st.Generation++
		st.Account = "second@example.com"
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: "other-account-token", ExpiresAt: time.Now().Add(time.Hour)}}
		return nil
	})
	require.NoError(t, err)
	_, err = r.Account(testCtx(t), f.docs, 1)
	require.ErrorContains(t, err, "connection_changed")
	account, err = r.Account(testCtx(t), f.docs, 2)
	require.NoError(t, err)
	assert.Equal(t, "second@example.com", account)
}

// A reconnect during a listing, or between its checks and its write, saves
// nothing and fails the listing with connection_changed.
func TestGatewayCatalogReconnected(t *testing.T) {
	t.Parallel()
	reconnect := func(f *gatewayFixture, conn *connection.Connection) error {
		_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
			st.Generation++
			return nil
		})
		return err
	}
	t.Run("DuringListing", func(t *testing.T) {
		t.Parallel()
		var started atomic.Pointer[gatewayFixture]
		pages := listPages(`{"name":"search"}`)
		f := newGatewayFixture(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string) {
			f := started.Load()
			assert.NoError(t, reconnect(f, f.docs))
			pages(w, r, id, cursor)
		})
		started.Store(f)
		_, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
		require.ErrorContains(t, err, "connection_changed")
		f.assertNoGatewayCatalog(t)
	})
	t.Run("AtWrite", func(t *testing.T) {
		t.Parallel()
		f := newGatewayFixture(t, listPages(`{"name":"search"}`))
		r := f.gatewayReader(t, func(cfg *toolcatalog.Config) {
			cfg.Store = stallingStore{Store: cfg.Store, stall: func(_ context.Context, conn *connection.Connection) error {
				return reconnect(f, conn)
			}}
		})
		_, err := r.GatewayCatalog(testCtx(t), f.docs)
		require.ErrorContains(t, err, "connection_changed")
		f.assertNoGatewayCatalog(t)
	})
}

// A 401 reports the token to the broker once and lists again with the
// token it returns, which a second 401 does not repeat. Each token is
// removed from the catalog, also in the form without the outer whitespace
// that HTTP sent.
func TestGatewayCatalogRejected(t *testing.T) {
	t.Parallel()
	pages := listPages(`{"name":"search","description":"Old oauth-secret-token, new renewed-secret-token."}`)
	var rejectAll atomic.Bool
	f := newGatewayFixture(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string) {
		if rejectAll.Load() || r.Header.Get("Authorization") == "Bearer "+gatewayToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		pages(w, r, id, cursor)
	})
	source := &fakeTokenSource{token: gatewayToken + "\t", renewed: "renewed-secret-token"}
	f.source = source

	catalog, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, "Old *******, new *******.", catalog.Tools[0].Description)
	assert.Equal(t, []string{gatewayToken + "\t"}, source.rejectedTokens())

	rejectAll.Store(true)
	f.clock.advance(catalogMaxAge)
	_, err = f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.ErrorContains(t, err, "auth_rejected")
	assert.Len(t, source.rejectedTokens(), 2)
}

// A 403 Bearer challenge of insufficient_scope fails the listing, naming
// the scope of that challenge, its quoted value decoded and the token
// masked, and reports no rejected token. Another challenge's parameters,
// and whitespace around "=", change nothing.
func TestGatewayCatalogInsufficientScope(t *testing.T) {
	t.Parallel()
	f := newGatewayFixture(t, func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
		w.Header().Add("WWW-Authenticate", `Basic realm="docs", Bearer realm="docs", error = "insufficient_scope", scope = "docs.read \"admin\" oauth-secret-token"`)
		w.Header().Add("WWW-Authenticate", `Bearer error="invalid_token", scope="other"`)
		w.WriteHeader(http.StatusForbidden)
	})
	source := &fakeTokenSource{token: gatewayToken}
	f.source = source

	_, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.ErrorContains(t, err, `insufficient_scope: the server needs the scope "docs.read \"admin\" *******"`)
	assert.NotContains(t, err.Error(), gatewayToken)
	assert.Empty(t, source.rejectedTokens())
}

// A failed refresh gives a fixed outcome: upstream_unavailable for a
// reason that may pass, and reconnect_required for a refresh token that
// the provider refused. Neither holds the provider's text, which echoes
// the expired token, nor the token endpoint's URL.
func TestGatewayCatalogRefreshFailed(t *testing.T) {
	t.Parallel()
	const expired = "expired-secret-token"
	tests := []struct {
		name    string
		status  int
		code    string
		wantErr string
	}{
		{name: "Transient", status: http.StatusInternalServerError, code: "server_error", wantErr: "upstream_unavailable"},
		{name: "InvalidGrant", status: http.StatusBadRequest, code: "invalid_grant", wantErr: "reconnect required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var tokenURL string
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprintf(w, `{"error":%q,"error_description":"echo %s from %s"}`, tt.code, expired, tokenURL)
			}))
			t.Cleanup(provider.Close)
			tokenURL = provider.URL + "/token"
			f := newGatewayFixtureAt(t, listPages(`{"name":"search"}`), tokenURL, func(st *connection.TokenState) {
				st.RefreshToken = "refresh-secret-token"
				st.AccessTokens = map[string]connection.AccessToken{"": {Token: expired, ExpiresAt: time.Now().Add(-time.Minute)}}
			})

			_, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
			require.ErrorContains(t, err, tt.wantErr)
			for _, secret := range []string{expired, "refresh-secret-token", provider.URL, "echo"} {
				assert.NotContains(t, err.Error(), secret)
			}
			assert.Empty(t, f.srv.requests())
		})
	}
}

// gatewayFixture is an OAuth mcp connection, docs, of the fixture's store,
// connected at generation 1 to a TLS MCP server, with a source of its
// tokens: by default a broker that reads the token state on each request,
// as the gateway's.
type gatewayFixture struct {
	*fixture
	docs   *connection.Connection
	srv    *staticMCP
	source broker.Source
}

// A gateway call of an OAuth connection sends its token only to the
// connection's URL. A transport keeps the token it started with, and one
// made after a 401 that the call reported sends the token that the broker
// returned. While an attempt holds the connection, each call masks every
// token sent to it, the tokens of earlier calls included, and the URL's
// path.
func TestGatewayTokenCall(t *testing.T) {
	t.Parallel()
	own, other := newTokenServer(t), newTokenServer(t)
	roots := x509.NewCertPool()
	roots.AddCert(own.srv.Certificate())
	roots.AddCert(other.srv.Certificate())
	source := &fakeTokenSource{token: "first-oauth-token", renewed: "second-oauth-token"}
	lister := toolcatalog.NewGatewayMCPLister(source, mcpprobe.New(roots))
	conn := &connection.Connection{ID: "conn-1", Name: "docs", Provider: connection.ProviderMCP, Resource: own.srv.URL + gatewayPath}
	release := lister.Hold(conn)
	defer release()
	current := func(context.Context) error { return nil }

	first, err := lister.Call(testCtx(t), conn, current)
	require.NoError(t, err)
	assert.Equal(t, conn.Resource, first.Endpoint())
	session := first.Transport()
	require.NoError(t, roundTrip(t, session, conn.Resource))
	require.NoError(t, first.Rejected(testCtx(t)))
	require.NoError(t, roundTrip(t, session, conn.Resource))
	require.NoError(t, roundTrip(t, first.Transport(), conn.Resource))
	require.Error(t, roundTrip(t, first.Transport(), other.srv.URL+gatewayPath))
	assert.Equal(t, []string{"Bearer first-oauth-token", "Bearer first-oauth-token", "Bearer second-oauth-token"}, own.authorizations())
	assert.Empty(t, other.authorizations())
	assert.Equal(t, []string{"first-oauth-token"}, source.rejectedTokens())

	source.token = "third-oauth-token"
	later, err := lister.Call(testCtx(t), conn, current)
	require.NoError(t, err)
	assert.Equal(t, "a ******* b ******* c ******* d *******",
		later.Mask("a first-oauth-token b second-oauth-token c third-oauth-token d path-secret-value"))
}

// Overlapping attempts on one connection: a token stays masked while an
// attempt that held the connection when the token was sent lasts, and is
// no longer masked once each of them ended.
func TestGatewayTokenHolds(t *testing.T) {
	t.Parallel()
	own := newTokenServer(t)
	roots := x509.NewCertPool()
	roots.AddCert(own.srv.Certificate())
	source := &fakeTokenSource{}
	lister := toolcatalog.NewGatewayMCPLister(source, mcpprobe.New(roots))
	conn := &connection.Connection{ID: "conn-1", Name: "docs", Provider: connection.ProviderMCP, Resource: own.srv.URL + gatewayPath}
	current := func(context.Context) error { return nil }
	send := func(token string) *toolcatalog.TokenCall {
		source.token = token
		call, err := lister.Call(testCtx(t), conn, current)
		require.NoError(t, err)
		require.NoError(t, roundTrip(t, call.Transport(), conn.Resource))
		return call
	}

	releaseA := lister.Hold(conn)
	send("token-a")
	releaseB := lister.Hold(conn)
	send("token-b")
	releaseA()
	call := send("token-c")
	assert.Equal(t, "token-a ******* *******", call.Mask("token-a token-b token-c"),
		"token-a ended with the only attempt that held it")
	releaseB()
	call = send("token-d")
	assert.Equal(t, "token-a token-b token-c *******", call.Mask("token-a token-b token-c token-d"))
}

// The token that the broker returns after a 401 is never sent once the
// connection changed: Rejected fails with the error of current, and the
// call keeps its first token.
func TestGatewayTokenCallChanged(t *testing.T) {
	t.Parallel()
	own := newTokenServer(t)
	roots := x509.NewCertPool()
	roots.AddCert(own.srv.Certificate())
	source := &fakeTokenSource{token: "first-oauth-token", renewed: "other-account-token"}
	lister := toolcatalog.NewGatewayMCPLister(source, mcpprobe.New(roots))
	conn := &connection.Connection{ID: "conn-1", Name: "docs", Provider: connection.ProviderMCP, Resource: own.srv.URL + gatewayPath}
	errChanged := errors.New("connection_changed")
	var checks atomic.Int32
	current := func(context.Context) error {
		if checks.Add(1) > 1 {
			return errChanged
		}
		return nil
	}

	call, err := lister.Call(testCtx(t), conn, current)
	require.NoError(t, err)
	require.ErrorIs(t, call.Rejected(testCtx(t)), errChanged)
	require.NoError(t, roundTrip(t, call.Transport(), conn.Resource))
	assert.Equal(t, []string{"Bearer first-oauth-token"}, own.authorizations())
}

// tokenServer records the Authorization header of each request.
type tokenServer struct {
	srv *httptest.Server

	mu    sync.Mutex
	auths []string
}

func newTokenServer(t *testing.T) *tokenServer {
	t.Helper()
	s := &tokenServer{}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.auths = append(s.auths, r.Header.Get("Authorization"))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *tokenServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auths...)
}

// roundTrip sends a POST to url through transport.
func roundTrip(t *testing.T, transport http.RoundTripper, url string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(testCtx(t), http.MethodPost, url, nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// newGatewayFixture returns a fixture whose stored token is gatewayToken.
func newGatewayFixture(t *testing.T, list listFunc) *gatewayFixture {
	t.Helper()
	return newGatewayFixtureAt(t, list, "https://auth.example.com/token", func(st *connection.TokenState) {
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: gatewayToken, ExpiresAt: time.Now().Add(time.Hour)}}
	})
}

// newGatewayFixtureAt returns a fixture whose app refreshes at tokenURL and
// whose token state state sets.
func newGatewayFixtureAt(t *testing.T, list listFunc, tokenURL string, state func(*connection.TokenState)) *gatewayFixture {
	t.Helper()
	f := newFixture(t)
	srv := newStaticMCP(t, list)
	ctx := testCtx(t)
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: "client",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: tokenURL},
	})
	require.NoError(t, err)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: srv.srv.URL + gatewayPath,
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		state(st)
		return nil
	})
	require.NoError(t, err)
	stores := file.NewServerStores(f.cfg)
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	source, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	return &gatewayFixture{fixture: f, docs: conn, srv: srv, source: source}
}

// gatewayReader returns a reader of a process of its own that lists the
// connection for the gateway, trusting the fixture's server.
func (f *gatewayFixture) gatewayReader(t *testing.T, opts ...func(*toolcatalog.Config)) *toolcatalog.Reader {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(f.srv.srv.Certificate())
	return f.reader(t, &fakeLister{}, append([]func(*toolcatalog.Config){func(cfg *toolcatalog.Config) {
		cfg.Gateway = toolcatalog.NewGatewayMCPLister(f.source, mcpprobe.New(roots))
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	}}, opts...)...)
}

// saveShared saves a fresh catalog that the connection's other readers
// share, as a check after consent does.
func (f *gatewayFixture) saveShared(t *testing.T) *connection.Catalog {
	t.Helper()
	catalog, err := f.store.SaveCatalog(testCtx(t), f.docs, &connection.Catalog{
		Service:  staticService,
		ListedAt: f.clock.now(),
		Tools:    []connection.Tool{{Name: "probed", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	})
	require.NoError(t, err)
	return catalog
}

func (f *gatewayFixture) assertNoGatewayCatalog(t *testing.T) {
	t.Helper()
	_, err := f.store.Catalog(testCtx(t), f.docs, gatewayService)
	assert.ErrorIs(t, err, connection.ErrCatalogNotFound)
}

// fakeTokenSource hands out token, and renewed once a token is rejected,
// recording each rejected token.
type fakeTokenSource struct {
	token   string
	renewed string

	mu       sync.Mutex
	rejected []string
}

func (s *fakeTokenSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return s.token, time.Hour, nil
}

func (s *fakeTokenSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return s.renewed, time.Hour, nil
}

func (s *fakeTokenSource) rejectedTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rejected...)
}
