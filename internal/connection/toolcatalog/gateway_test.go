// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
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

// A gateway catalog of a generation that a reconnect replaced reads as
// missing, so the gateway lists again.
func TestGatewayCatalogAfterReconnect(t *testing.T) {
	t.Parallel()
	f := newGatewayFixture(t, listPages(`{"name":"search"}`))
	r := f.gatewayReader(t)

	_, err := r.GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	require.NoError(t, f.rotate(f.docs))
	listed, err := r.GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, int64(2), listed.Generation)
	assert.Len(t, f.srv.requests(), 6)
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
// removed from the catalog.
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
	f.source.renewed = "renewed-secret-token"

	catalog, err := f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.NoError(t, err)
	assert.Equal(t, "Old *******, new *******.", catalog.Tools[0].Description)
	assert.Equal(t, []string{gatewayToken}, f.source.rejectedTokens())

	rejectAll.Store(true)
	f.clock.advance(catalogMaxAge)
	_, err = f.gatewayReader(t).GatewayCatalog(testCtx(t), f.docs)
	require.ErrorContains(t, err, "auth_rejected")
	assert.Len(t, f.source.rejectedTokens(), 2)
}

// gatewayFixture is an OAuth mcp connection, docs, of the fixture's store,
// connected at generation 1 to a TLS MCP server, with a source of its
// tokens.
type gatewayFixture struct {
	*fixture
	docs   *connection.Connection
	srv    *staticMCP
	source *fakeTokenSource
}

func newGatewayFixture(t *testing.T, list listFunc) *gatewayFixture {
	t.Helper()
	f := newFixture(t)
	srv := newStaticMCP(t, list)
	ctx := testCtx(t)
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "docs", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: "client",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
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
		return nil
	})
	require.NoError(t, err)
	return &gatewayFixture{fixture: f, docs: conn, srv: srv, source: &fakeTokenSource{token: gatewayToken}}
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

// fakeTokenSource hands out token, and renewed once a token is rejected.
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
