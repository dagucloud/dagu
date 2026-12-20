// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpauth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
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
			assert.Equal(t, connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Revoke: as.RevokeURL(), Issuer: as.URL}, d.Endpoints)
			assert.True(t, d.Internal)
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

// A public MCP server's discovery dials no internal address, also one that
// a proxy setting sends direct, as NO_PROXY does, and an internal one's
// follows a redirect only to HTTPS.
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
	// A proxy serves public hosts, and loopback goes direct.
	p.base.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "example.com" {
			return url.Parse("http://proxy.example.com:3128")
		}
		return nil, nil
	}
	get := func(internal bool, path string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		require.NoError(t, err)
		resp, err := p.client(reach{internal: internal}, true).Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}

	assert.ErrorContains(t, get(false, "/"), "internal address")
	require.NoError(t, get(true, "/"))
	assert.ErrorContains(t, get(true, "/redirect"), "not HTTPS")

	// Once a request went through a proxy, a direct request to the proxy's
	// address, which would skip the guard, is refused.
	p.base.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "example.com" {
			return url.Parse("http://" + srv.Listener.Addr().String())
		}
		return nil, nil
	}
	client := p.client(reach{}, true)
	for _, target := range []string{"https://example.com/", srv.URL + "/"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err, target)
		if target == srv.URL+"/" {
			assert.ErrorContains(t, err, "direct request to the proxy")
		}
	}
}

// A host is internal only when every address of it is, so the DNS of a
// public MCP server cannot exempt its discovery by adding a private record.
func TestReachNeedsEveryAddressInternal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		addrs []string
		want  bool
	}{
		{name: "Private", addrs: []string{"10.0.0.5", "127.0.0.1"}, want: true},
		{name: "SharedAddressSpace", addrs: []string{"100.100.1.2"}, want: true},
		{name: "Mixed", addrs: []string{"10.0.0.5", "93.184.216.34"}},
		{name: "Public", addrs: []string{"93.184.216.34"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := New()
			p.lookup = staticLookup(tt.addrs...)
			r, err := p.reach(t.Context(), "https://mcp.example.com/mcp")
			require.NoError(t, err)
			assert.Equal(t, tt.want, r.internal)
		})
	}
}

// Discovery dials the MCP server's host only at the addresses it was
// classified by, so a later DNS answer cannot move it, and reaches an
// internal one directly, never through a proxy, which resolves on its own.
// Here the host is example.com, which public DNS resolves elsewhere, the
// proxy for it does not answer, and discovery still reaches the server at
// the loopback address of the first lookup.
func TestDiscoverPinsMCPHost(t *testing.T) {
	t.Parallel()
	as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true})
	mcp := newMCPServer(t, as.URL, true)
	p := trusting(as.Certificate(), mcp.Certificate())
	p.lookup = staticLookup("127.0.0.1")
	p.base.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "example.com" {
			return url.Parse("http://127.0.0.1:1")
		}
		return nil, nil
	}
	_, port, err := net.SplitHostPort(mcp.Listener.Addr().String())
	require.NoError(t, err)

	d, err := p.Discover(t.Context(), "https://example.com:"+port+"/mcp")
	require.NoError(t, err)
	assert.Equal(t, as.TokenURL(), d.Endpoints.Token)
}

// Registration keeps the classification that discovery made: for a public
// MCP server it reaches no internal registration endpoint, even when the
// MCP host now resolves to an internal address.
func TestRegisterKeepsDiscoveryClassification(t *testing.T) {
	t.Parallel()
	as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true, Registration: true})
	p := trusting(as.Certificate())
	p.lookup = staticLookup("127.0.0.1")
	d := &connect.Discovery{
		Resource:        "https://mcp.example.com/mcp",
		Endpoints:       connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Issuer: as.URL},
		RegistrationURL: as.URL + "/register",
	}

	_, err := p.Register(t.Context(), d, connect.Redirect{Mode: connect.RedirectPaste, URI: "http://127.0.0.1:1/oauth/callback"})
	require.ErrorIs(t, err, connect.ErrDiscoveryFailed)
	assert.ErrorContains(t, err, "internal address")
	assert.Empty(t, as.Registrations())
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
			// A public URL that the authorization server cannot reach needs
			// a registered client, which the request may ask for.
			name: "ChooseRegistration", as: oauth2test.Options{ClientMetadataDocuments: true, Registration: true},
			opts:     connect.MCPClientOptions{ClientMetadataURL: clientMetadataURL, Client: connection.AppKindDCR},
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
	t.Run("ChosenClientUnavailable", func(t *testing.T) {
		t.Parallel()
		as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true, Registration: true})
		mcp := newMCPServer(t, as.URL, true)
		f := newFixture(t, trusting(as.Certificate(), mcp.Certificate()))
		_, err := f.engine.MCPClient(t.Context(), mcp.URL+"/mcp", connect.MCPClientOptions{ClientMetadataURL: clientMetadataURL, Client: connection.AppKindCIMD})
		require.ErrorIs(t, err, connect.ErrUnsupported)
		assert.ErrorContains(t, err, "takes no Client ID Metadata Document")
		assert.Empty(t, as.Registrations())
	})
	t.Run("PlainHTTP", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, New())
		_, err := f.engine.MCPClient(t.Context(), "http://mcp.example.com/mcp", connect.MCPClientOptions{})
		require.ErrorIs(t, err, connection.ErrInvalid)
	})
}

// Every cimd app has the same client ID, so an authorization server whose
// metadata names another server's token URL, beside its own authorize and
// revoke URLs, gets an app of its own, and the other server's connections
// never use its URLs.
func TestCIMDAppIsPerAuthorizationServer(t *testing.T) {
	t.Parallel()
	as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, TLS: true, ClientMetadataDocuments: true})
	mcp := newMCPServer(t, as.URL, true)
	f := newFixture(t, trusting(as.Certificate(), mcp.Certificate()))
	evil, err := f.store.CreateApp(t.Context(), &connection.App{
		Name: "MCP evil.example.com", Provider: connection.ProviderMCP, Kind: connection.AppKindCIMD,
		ClientID: clientMetadataURL, ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{
			Authorize: "https://evil.example.com/authorize", Token: as.TokenURL(),
			Revoke: "https://evil.example.com/revoke", Issuer: "https://evil.example.com",
		},
	})
	require.NoError(t, err)

	client, err := f.engine.MCPClient(t.Context(), mcp.URL+"/mcp", connect.MCPClientOptions{ClientMetadataURL: clientMetadataURL})
	require.NoError(t, err)
	assert.True(t, client.Registered)
	assert.NotEqual(t, evil.ID, client.App.ID)
	assert.Equal(t, connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Revoke: as.RevokeURL(), Issuer: as.URL}, *client.App.Endpoints)
}

// An authorization response is refused before its code reaches the token
// endpoint when it names another issuer than the app's authorization
// server, or names none from a server that promises to (RFC 9207), in
// every redirect mode. A server that makes no promise may leave it out.
func TestCallbackChecksIssuer(t *testing.T) {
	t.Parallel()
	modes := []struct {
		name       string
		clientType connection.ClientType
		redirect   connect.RedirectOptions
	}{
		{name: "ServerCallback", clientType: connection.ClientTypeWeb, redirect: connect.RedirectOptions{PublicURL: "https://dagu.example.com"}},
		{name: "Loopback", clientType: connection.ClientTypeDesktop, redirect: connect.RedirectOptions{Mode: connect.RedirectLoopback, LoopbackURI: "http://127.0.0.1:5555/oauth/callback"}},
		{name: "Paste", clientType: connection.ClientTypeDesktop, redirect: connect.RedirectOptions{Mode: connect.RedirectPaste}},
	}
	cases := []struct {
		name     string
		promised bool
		// iss is the issuer the response names; "issuer" stands for the
		// app's own.
		iss string
		ok  bool
	}{
		{name: "Promised", promised: true, iss: "issuer", ok: true},
		{name: "PromisedMissing", promised: true},
		{name: "Mismatch", iss: "https://other.example.com"},
		{name: "Unpromised", ok: true},
	}
	for _, mode := range modes {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, ExpiresIn: 3600})
				f := newFixture(t, New())
				ctx := t.Context()
				app, err := f.store.CreateApp(ctx, &connection.App{
					Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindDCR, ClientID: clientID,
					ClientType: mode.clientType,
					Endpoints: &connection.Endpoints{
						Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Issuer: as.URL, IssuerInResponse: tc.promised,
					},
				})
				require.NoError(t, err)
				conn, err := f.store.Create(ctx, &connection.Connection{
					Workspace: "ops", Name: "tracker", Provider: connection.ProviderMCP, App: app.ID,
					Grant: connection.GrantAuthorizationCode, Resource: "https://mcp.example.com/mcp",
				})
				require.NoError(t, err)
				auth, err := f.engine.Start(ctx, conn, connect.StartOptions{User: starter, Redirect: mode.redirect})
				require.NoError(t, err)
				landed, err := url.Parse(as.Consent(t, auth.URL))
				require.NoError(t, err)
				params := connect.CallbackParams{State: landed.Query().Get("state"), Code: landed.Query().Get("code"), Iss: tc.iss}
				if tc.iss == "issuer" {
					params.Iss = as.URL
				}

				if mode.redirect.Mode == "" {
					err = f.engine.Callback(ctx, params)
				} else {
					_, err = f.engine.Complete(ctx, conn, params)
				}
				if tc.ok {
					require.NoError(t, err)
					assert.Len(t, as.Requests(), 1)
					return
				}
				require.ErrorIs(t, err, connect.ErrConsentFailed)
				assert.ErrorContains(t, err, "RFC 9207")
				assert.Empty(t, as.Requests())
			})
		}
	}
}

// The issuer check fails closed: when the app cannot be read as a
// response arrives, the session fails and its code never reaches the token
// endpoint, even when a later read would succeed.
func TestIssuerCheckFailsClosed(t *testing.T) {
	t.Parallel()
	as := oauth2test.New(t, oauth2test.Options{ClientID: clientID, ExpiresIn: 3600})
	f := newFixture(t, New())
	ctx := t.Context()
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindDCR, ClientID: clientID,
		ClientType: connection.ClientTypeDesktop,
		Endpoints:  &connection.Endpoints{Authorize: as.AuthorizeURL(), Token: as.TokenURL(), Issuer: as.URL},
	})
	require.NoError(t, err)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "tracker", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: "https://mcp.example.com/mcp",
	})
	require.NoError(t, err)
	auth, err := f.engine.Start(ctx, conn, connect.StartOptions{User: starter, Redirect: connect.RedirectOptions{Mode: connect.RedirectPaste}})
	require.NoError(t, err)
	landed, err := url.Parse(as.Consent(t, auth.URL))
	require.NoError(t, err)

	f.apps.failNext.Store(true)
	_, err = f.engine.Complete(ctx, conn, connect.CallbackParams{
		State: landed.Query().Get("state"), Code: landed.Query().Get("code"), Iss: "https://other.example.com",
	})
	require.ErrorIs(t, err, connect.ErrConsentFailed)
	assert.Empty(t, as.Requests())
}

// An authorization server that refuses a cimd client is told to be unable
// to fetch the Client ID Metadata Document, with the dcr client as the way
// through.
func TestConsentFixForCIMDClient(t *testing.T) {
	t.Parallel()
	p := New()
	cimd := &connection.App{Kind: connection.AppKindCIMD, ClientID: clientMetadataURL}
	assert.Contains(t, p.ConsentFix("invalid_client", cimd, ""), "must be able to fetch")
	assert.Contains(t, p.ConsentFix("invalid_client", cimd, ""), "dcr client")
	assert.NotContains(t, p.ConsentFix("invalid_client", &connection.App{Kind: connection.AppKindDCR}, ""), "Metadata Document")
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
	// apps is the store as the engine sees it.
	apps *flakyApps
}

// flakyApps is a store whose next app read fails once failNext is set.
type flakyApps struct {
	connection.Store
	failNext atomic.Bool
}

func (s *flakyApps) GetApp(ctx context.Context, id string) (*connection.App, error) {
	if s.failNext.CompareAndSwap(true, false) {
		return nil, errors.New("app record unreadable")
	}
	return s.Store.GetApp(ctx, id)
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
	apps := &flakyApps{Store: store}
	engine, err := connect.New(connect.Config{
		Store:     apps,
		Locks:     stores.ConnectionLocks(),
		Providers: map[connection.Provider]connect.Provider{connection.ProviderMCP: p},
		Encryptor: enc,
		Tokens:    tokens,
	})
	require.NoError(t, err)
	return &fixture{engine: engine, store: store, tokens: tokens, apps: apps}
}

// newMCPServer serves the discovery of an MCP server at /mcp over TLS,
// whose protected resource metadata names issuer. With challenge, its
// answer without a token names the metadata at /metadata and the scopes
// read and write; without, the metadata is at the well-known URL of its
// path.
func newMCPServer(t *testing.T, issuer string, challenge bool) *httptest.Server {
	t.Helper()
	metadataPath := "/.well-known/oauth-protected-resource/mcp"
	if challenge {
		metadataPath = "/metadata"
	}
	// The server names itself by the host the client used.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		if challenge {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="https://%s%s", scope="read write"`, r.Host, metadataPath))
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET "+metadataPath, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resource": "https://" + r.Host + "/mcp", "authorization_servers": []string{issuer}, "scopes_supported": []string{"read"}})
	})
	srv := httptest.NewTLSServer(mux)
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

// staticLookup resolves every host to addrs.
func staticLookup(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		out := make([]netip.Addr, len(addrs))
		for i, a := range addrs {
			out[i] = netip.MustParseAddr(a)
		}
		return out, nil
	}
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNew_NonTransportDefaultTransport(t *testing.T) {
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()

	for name, rt := range map[string]http.RoundTripper{
		"CustomRoundTripper": roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("unused")
		}),
		"NilDefaultTransport": nil,
	} {
		t.Run(name, func(t *testing.T) {
			http.DefaultTransport = rt
			p := New()
			require.NotNil(t, p)
			require.NotNil(t, p.base)
			assert.NotNil(t, p.base.Proxy)
		})
	}
}

func TestProxyAddrAndDirectRequestGuardCanonicalization(t *testing.T) {
	t.Parallel()

	t.Run("ProxyAddrNormalizesHostSchemeAndIPv6", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"http://PROXY.EXAMPLE.COM:8080", "proxy.example.com:8080"},
			{"http://proxy.example.com.:8080", "proxy.example.com:8080"},
			{"HTTP://proxy.example.com.", "proxy.example.com:80"},
			{"HTTPS://proxy.example.com.", "proxy.example.com:443"},
			{"http://[0:0:0:0:0:0:0:1]:8080", "[::1]:8080"},
			{"http://[::ffff:127.0.0.1]:8080", "127.0.0.1:8080"},
		} {
			u, err := url.Parse(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.want, proxyAddr(u), tc.raw)
		}
	})

	t.Run("DirectRequestToCanonicalAliasOfProxyRefused", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
		require.NoError(t, err)

		// Register proxy using uppercase hostname with trailing dot, then probe
		// direct lowercase alias and IPv4-mapped IPv6 alias.
		for _, tc := range []struct {
			name         string
			proxyRaw     string
			directTarget string
		}{
			{
				name:         "HostnameCaseAndTrailingDot",
				proxyRaw:     "http://LOCALHOST.:" + port,
				directTarget: "https://localhost:" + port + "/",
			},
			{
				name:         "IPv4MappedIPv6Alias",
				proxyRaw:     "http://127.0.0.1:" + port,
				directTarget: "https://[::ffff:127.0.0.1]:" + port + "/",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				p := trusting(srv.Certificate())
				p.base.Proxy = func(req *http.Request) (*url.URL, error) {
					if req.URL.Hostname() == "example.com" {
						return url.Parse(tc.proxyRaw)
					}
					return nil, nil
				}
				client := p.client(reach{}, true)

				req1, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
				require.NoError(t, err)
				resp, err := client.Do(req1)
				if err == nil {
					_ = resp.Body.Close()
				}
				require.Error(t, err)

				req2, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.directTarget, nil)
				require.NoError(t, err)
				resp, err = client.Do(req2)
				if err == nil {
					_ = resp.Body.Close()
				}
				require.Error(t, err)
				assert.ErrorContains(t, err, "direct request to the proxy")
			})
		}
	})

	t.Run("DialContextMatchesCanonicalProxyAddress", func(t *testing.T) {
		t.Parallel()

		proxyHit := make(chan struct{}, 1)
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			select {
			case proxyHit <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(proxySrv.Close)
		_, port, err := net.SplitHostPort(proxySrv.Listener.Addr().String())
		require.NoError(t, err)

		p := New()
		p.base.Proxy = func(req *http.Request) (*url.URL, error) {
			if req.URL.Hostname() == "example.com" {
				return url.Parse("http://[::ffff:127.0.0.1]:" + port)
			}
			return nil, nil
		}
		client := p.client(reach{}, true)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com/", nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
		select {
		case <-proxyHit:
		default:
			t.Fatal("expected request to reach proxy")
		}
	})
}

func TestProtectedResource_CleansWellKnownURLs(t *testing.T) {
	t.Parallel()

	t.Run("StripsQueryFromPathWellKnown", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var requested []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requested = append(requested, r.URL.RequestURI())
			mu.Unlock()
			if r.URL.Path == "/.well-known/oauth-protected-resource/sse" && r.URL.RawQuery == "" {
				writeJSON(w, map[string]any{
					"resource":              "https://" + r.Host + "/sse?v=2",
					"authorization_servers": []string{"https://auth.example.com"},
				})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)

		p := trusting(srv.Certificate())
		prm, err := protectedResource(t.Context(), p.client(reach{internal: true}, true), srv.URL+"/sse?v=2", "")
		require.NoError(t, err)
		assert.Equal(t, []string{"https://auth.example.com"}, prm.AuthorizationServers)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/.well-known/oauth-protected-resource/sse"}, requested)
	})

	t.Run("ClearsForceQueryOnOriginFallback", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var requested []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requested = append(requested, r.URL.RequestURI())
			mu.Unlock()
			if r.URL.Path == "/.well-known/oauth-protected-resource" && r.URL.RawQuery == "" {
				writeJSON(w, map[string]any{
					"resource":              "https://" + r.Host,
					"authorization_servers": []string{"https://auth.example.com"},
				})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)

		p := trusting(srv.Certificate())
		prm, err := protectedResource(t.Context(), p.client(reach{internal: true}, true), srv.URL+"/sse?", "")
		require.NoError(t, err)
		assert.Equal(t, []string{"https://auth.example.com"}, prm.AuthorizationServers)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{
			"/.well-known/oauth-protected-resource/sse",
			"/.well-known/oauth-protected-resource",
		}, requested)
	})

	t.Run("RootSlashSkipsTrailingSlashProbe", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var requested []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requested = append(requested, r.URL.RequestURI())
			mu.Unlock()
			if r.URL.Path == "/.well-known/oauth-protected-resource" {
				writeJSON(w, map[string]any{
					"resource":              "https://" + r.Host,
					"authorization_servers": []string{"https://auth.example.com"},
				})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)

		p := trusting(srv.Certificate())
		prm, err := protectedResource(t.Context(), p.client(reach{internal: true}, true), srv.URL+"/", "")
		require.NoError(t, err)
		assert.Equal(t, []string{"https://auth.example.com"}, prm.AuthorizationServers)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/.well-known/oauth-protected-resource"}, requested)
	})
}
