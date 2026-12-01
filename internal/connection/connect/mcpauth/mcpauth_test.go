// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpauth

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

const (
	clientID          = "client"
	starter           = "alice"
	clientMetadataURL = "https://dagu.example.com/oauth/client-metadata.json"
)

// The authorization server is found from the resource_metadata of the MCP
// server's challenge, or from the well-known URL at its path without one.
// The scopes come from the challenge, else from the protected resource
// metadata, with offline_access, which the authorization server offers.
func TestDiscover(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		challenge  bool
		wantScopes []string
	}{
		{name: "Challenge", challenge: true, wantScopes: []string{"read", "write", "offline_access"}},
		{name: "WellKnown", wantScopes: []string{"read", "offline_access"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true, Registration: true})
			mcp := newMCPServer(t, as.URL, tt.challenge)
			p := trusting(as.Certificate(), mcp.Certificate())

			d, err := p.Discover(t.Context(), mcp.URL+"/mcp")
			require.NoError(t, err)
			assert.Equal(t, as.URL, d.Issuer)
			assert.Equal(t, connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Revoke: as.RevokeURL()}, d.Endpoints)
			assert.Equal(t, as.URL+"/register", d.RegistrationURL)
			assert.Equal(t, tt.wantScopes, d.Scopes)
		})
	}
}

// Discovery accepts authorization server metadata only for its issuer, and
// fetches only HTTPS URLs.
func TestDiscoverRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// issuer returns the issuer that the MCP server names, given a
		// TLS server whose metadata claims another issuer.
		issuer  func(liar string) string
		wantErr string
	}{
		{name: "IssuerMismatch", issuer: func(liar string) string { return liar }, wantErr: "does not match"},
		{name: "PlainHTTP", issuer: func(liar string) string { return "http" + liar[len("https"):] }, wantErr: "is not an HTTPS URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			liar := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{
					"issuer":                           "https://issuer.example.com",
					"authorization_endpoint":           "https://issuer.example.com/authorize",
					"token_endpoint":                   "https://issuer.example.com/token",
					"response_types_supported":         []string{"code"},
					"code_challenge_methods_supported": []string{"S256"},
				})
			}))
			t.Cleanup(liar.Close)
			mcp := newMCPServer(t, tt.issuer(liar.URL), true)

			_, err := trusting(liar.Certificate(), mcp.Certificate()).Discover(t.Context(), mcp.URL+"/mcp")
			require.ErrorIs(t, err, connect.ErrDiscoveryFailed)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A public MCP server's discovery dials no internal address, and an
// internal one's follows a redirect only to HTTPS.
func TestClientGuards(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://"+srv.Listener.Addr().String()+"/", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	p := trusting(srv.Certificate())
	get := func(internal bool, path string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		require.NoError(t, err)
		resp, err := p.client(internal, true).Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}

	assert.ErrorContains(t, get(false, "/"), "internal address")
	require.NoError(t, get(true, "/"))
	assert.ErrorContains(t, get(true, "/redirect"), "not HTTPS")
}

// A new mcp connection's client follows the MCP authorization spec's order:
// the authorization server's cimd app when it takes Client ID Metadata
// Documents and this server has a public HTTPS URL, created once; else a
// client registered for the connection, redirecting to the server callback
// with a public URL and to the paste redirect without one; else a failure
// that says what to register.
func TestMCPClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		as       oauth2test.Options
		opts     connect.MCPClientOptions
		wantKind connection.AppKind
		// wantRedirect is the redirect URI that a registration asks for.
		wantRedirect string
		wantType     connection.ClientType
	}{
		{
			name: "ClientMetadataDocument", as: oauth2test.Options{ClientMetadataDocuments: true, Registration: true},
			opts: connect.MCPClientOptions{ClientMetadataURL: clientMetadataURL}, wantKind: connection.AppKindCIMD, wantType: connection.ClientTypeWeb,
		},
		{
			name: "RegisterWithoutPublicURL", as: oauth2test.Options{ClientMetadataDocuments: true, Registration: true},
			wantKind: connection.AppKindDCR, wantRedirect: "http://127.0.0.1:1/oauth/callback", wantType: connection.ClientTypeDesktop,
		},
		{
			name: "RegisterWeb", as: oauth2test.Options{Registration: true},
			opts:     connect.MCPClientOptions{PublicURL: "https://dagu.example.com", ClientMetadataURL: clientMetadataURL},
			wantKind: connection.AppKindDCR, wantRedirect: "https://dagu.example.com/oauth/callback", wantType: connection.ClientTypeWeb,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.as.ClientID, tt.as.TLS = clientID, true
			as := oauth2test.New(t, tt.as)
			mcp := newMCPServer(t, as.URL, true)
			f := newFixture(t, trusting(as.Certificate(), mcp.Certificate()))
			tt.opts.Name = "work"

			client, err := f.engine.MCPClient(t.Context(), mcp.URL+"/mcp", tt.opts)
			require.NoError(t, err)
			assert.True(t, client.Registered)
			assert.Equal(t, tt.wantKind, client.App.Kind)
			assert.Equal(t, tt.wantType, client.App.ClientType)
			assert.Empty(t, client.App.ClientSecret)
			assert.Equal(t, as.TokenURL(), client.App.Endpoints.Token)
			if tt.wantKind == connection.AppKindCIMD {
				assert.Equal(t, clientMetadataURL, client.App.ClientID)
				assert.Empty(t, as.Registrations())
				again, err := f.engine.MCPClient(t.Context(), mcp.URL+"/mcp", tt.opts)
				require.NoError(t, err)
				assert.False(t, again.Registered)
				assert.Equal(t, client.App.ID, again.App.ID)
				return
			}
			assert.Equal(t, "work", client.App.Name)
			registered := as.Registrations()
			require.Len(t, registered, 1)
			assert.Equal(t, []any{tt.wantRedirect}, registered[0]["redirect_uris"])
			assert.Equal(t, "none", registered[0]["token_endpoint_auth_method"])
		})
	}

	t.Run("NoClient", func(t *testing.T) {
		t.Parallel()
		as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true})
		mcp := newMCPServer(t, as.URL, true)
		f := newFixture(t, trusting(as.Certificate(), mcp.Certificate()))
		_, err := f.engine.MCPClient(t.Context(), mcp.URL+"/mcp", connect.MCPClientOptions{ClientMetadataURL: clientMetadataURL})
		require.ErrorIs(t, err, connect.ErrUnsupported)
		assert.ErrorContains(t, err, "redirect URI http://127.0.0.1:1/oauth/callback")
	})
	t.Run("PlainHTTP", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, New())
		_, err := f.engine.MCPClient(t.Context(), "http://mcp.example.com/mcp", connect.MCPClientOptions{})
		require.ErrorIs(t, err, connection.ErrInvalid)
	})
}

// A connect of an mcp connection, on an mcp app that a user registered,
// sends PKCE and the MCP server's canonical URL as the resource, in the
// authorization request and in the code exchange, and each refresh sends
// the resource too.
func TestConnectSendsResource(t *testing.T) {
	t.Parallel()
	as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, ExpiresIn: 3600})
	f := newFixture(t, New())
	ctx := t.Context()
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: clientID,
		ClientType: connection.ClientTypeDesktop,
		Endpoints:  &connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL()},
	})
	require.NoError(t, err)
	client, err := f.engine.MCPClient(ctx, "https://MCP.example.com:443/mcp", connect.MCPClientOptions{App: app.ID})
	require.NoError(t, err)
	const resource = "https://mcp.example.com/mcp"
	require.Equal(t, resource, client.Resource)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "tracker", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: client.Resource,
	})
	require.NoError(t, err)

	auth, err := f.engine.Start(ctx, conn, connect.StartOptions{User: starter, Redirect: connect.RedirectOptions{Mode: connect.RedirectPaste}})
	require.NoError(t, err)
	u, err := url.Parse(auth.URL)
	require.NoError(t, err)
	assert.Equal(t, resource, u.Query().Get("resource"))
	assert.Equal(t, "S256", u.Query().Get("code_challenge_method"))
	landed, err := url.Parse(as.Consent(t, auth.URL))
	require.NoError(t, err)
	_, err = f.engine.Complete(ctx, conn, connect.CallbackParams{State: landed.Query().Get("state"), Code: landed.Query().Get("code")})
	require.NoError(t, err)
	require.NoError(t, f.engine.Confirm(ctx, conn, auth.SessionID, starter))

	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		at := st.AccessTokens[""]
		at.ExpiresAt = time.Now().Add(-time.Minute)
		st.AccessTokens[""] = at
		return nil
	})
	require.NoError(t, err)
	_, _, err = f.tokens.Token(ctx, conn, "", broker.StepMinTTL)
	require.NoError(t, err)

	requests := as.Requests()
	require.Len(t, requests, 2)
	assert.Equal(t, "authorization_code", requests[0].GrantType)
	assert.NotEmpty(t, requests[0].Verifier)
	assert.Equal(t, resource, requests[0].Resource)
	assert.Equal(t, oauth2test.Request{GrantType: "refresh_token", Resource: resource}, requests[1])
}

type fixture struct {
	engine *connect.Engine
	store  connection.Store
	tokens *broker.Broker
}

func newFixture(t *testing.T, p *Provider) *fixture {
	t.Helper()
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	tokens, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	engine, err := connect.New(connect.Config{
		Store:     store,
		Locks:     stores.ConnectionLocks(),
		Providers: map[connection.Provider]connect.Provider{connection.ProviderMCP: p},
		Encryptor: enc,
		Tokens:    tokens,
	})
	require.NoError(t, err)
	return &fixture{engine: engine, store: store, tokens: tokens}
}

// newMCPServer serves the discovery of an MCP server at /mcp over TLS,
// whose protected resource metadata names issuer. With challenge, its
// answer without a token names the metadata at /metadata and the scopes
// read and write; without, the metadata is at the well-known URL of its
// path.
func newMCPServer(t *testing.T, issuer string, challenge bool) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	metadataPath := "/.well-known/oauth-protected-resource/mcp"
	if challenge {
		metadataPath = "/metadata"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
		if challenge {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s%s", scope="read write"`, srv.URL, metadataPath))
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET "+metadataPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{issuer}, "scopes_supported": []string{"read"}})
	})
	srv = httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// trusting returns a provider whose discovery, registration, and code
// exchange trust certs.
func trusting(certs ...*x509.Certificate) *Provider {
	p := New()
	pool := x509.NewCertPool()
	for _, cert := range certs {
		pool.AddCert(cert)
	}
	p.base.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return p
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
