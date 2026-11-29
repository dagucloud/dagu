// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package generic_test

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/generic"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

const (
	clientID     = "client"
	clientSecret = "client-secret"
	starter      = "alice"
)

var paste = connect.StartOptions{User: starter, Redirect: connect.RedirectOptions{Mode: connect.RedirectPaste}}

// A consent through an oauth2 app uses PKCE with S256 unless the app turns
// it off, and then sends neither challenge nor verifier. The account comes
// from the ID token of an OpenID Connect server, which must name the app's
// client. A server without one names no account, and the session is
// confirmed without one. The server takes the secret only in the way its
// case names, so the exchange finds that way.
func TestConnect(t *testing.T) {
	t.Parallel()
	verified := map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true}
	tests := []struct {
		name        string
		auth        oauth2test.AuthStyle
		claims      map[string]any
		disablePKCE bool
		wantAccount string
		wantID      string
		wantFailure bool
	}{
		{name: "PKCE", auth: oauth2test.AuthBasic, claims: verified, wantAccount: "user@example.com", wantID: "sub-1"},
		{name: "PKCEOff", auth: oauth2test.AuthForm, claims: verified, disablePKCE: true, wantAccount: "user@example.com", wantID: "sub-1"},
		{name: "NoIDToken", auth: oauth2test.AuthBasic},
		{name: "OtherAudience", auth: oauth2test.AuthBasic, claims: map[string]any{"sub": "sub-1", "aud": "other"}, wantFailure: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, oauth2test.Options{Auth: tt.auth, IDClaims: tt.claims, ExpiresIn: 3600}, func(app *connection.App) {
				app.DisablePKCE = tt.disablePKCE
			})
			conn := f.connection(t, connection.GrantAuthorizationCode)

			auth, err := f.engine.Start(t.Context(), conn, paste)
			require.NoError(t, err)
			u, err := url.Parse(auth.URL)
			require.NoError(t, err)
			assert.Equal(t, !tt.disablePKCE, u.Query().Has("code_challenge"))
			assert.Equal(t, "read write", u.Query().Get("scope"))

			_, err = f.engine.Complete(t.Context(), conn, f.callback(t, auth))
			if tt.wantFailure {
				require.ErrorIs(t, err, connect.ErrConsentFailed)
				return
			}
			require.NoError(t, err)
			status, err := f.engine.Session(t.Context(), conn, auth.SessionID)
			require.NoError(t, err)
			require.Equal(t, connect.PhaseConfirm, status.Phase, status.Reason)
			assert.Equal(t, tt.wantAccount, status.Account)
			assert.Equal(t, tt.wantID, status.AccountID)
			require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))

			st := f.state(t, conn)
			assert.Equal(t, connection.TokenStatusConnected, st.Status)
			assert.Equal(t, tt.wantAccount, st.Account)
			assert.NotEmpty(t, st.RefreshToken)
			exchange := f.server.Requests()[0]
			assert.Equal(t, "authorization_code", exchange.GrantType)
			assert.Equal(t, !tt.disablePKCE, exchange.Verifier != "")
		})
	}
}

// The broker refreshes an oauth2 connection at the app's token URL with
// HTTP Basic, and keeps the refresh token that the server rotated, so the
// next refresh succeeds.
func TestRefreshKeepsRotatedToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{Auth: oauth2test.AuthBasic, ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantAuthorizationCode)
	auth, err := f.engine.Start(t.Context(), conn, paste)
	require.NoError(t, err)
	_, err = f.engine.Complete(t.Context(), conn, f.callback(t, auth))
	require.NoError(t, err)
	require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))

	var refreshTokens []string
	for range 2 {
		f.expire(t, conn)
		token, _, err := f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
		require.NoError(t, err)
		st := f.state(t, conn)
		assert.Equal(t, st.AccessTokens[""].Token, token)
		refreshTokens = append(refreshTokens, st.RefreshToken)
	}
	assert.NotEqual(t, refreshTokens[0], refreshTokens[1])
	for _, r := range f.server.Requests()[1:] {
		assert.Equal(t, oauth2test.Request{GrantType: "refresh_token", Basic: true}, r)
	}
}

// A client_credentials connection fetches its token at create, with no
// session and no refresh token, and the broker fetches a new one at its
// expiry. The server takes the secret only in the form, which the fetch
// falls back to. A fetch that the server refuses leaves the connection
// pending with the provider's error, without the secret.
func TestClientCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{Auth: oauth2test.AuthForm, ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantClientCredentials)

	require.NoError(t, f.engine.Fetch(t.Context(), conn))
	st := f.state(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(1), st.Generation)
	assert.Empty(t, st.RefreshToken)
	assert.Equal(t, []string{"read", "write"}, st.GrantedScopes)

	f.expire(t, conn)
	token, _, err := f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.NoError(t, err)
	assert.Equal(t, f.state(t, conn).AccessTokens[""].Token, token)
	want := oauth2test.Request{GrantType: "client_credentials", Scope: "read write"}
	assert.Equal(t, []oauth2test.Request{want, want}, f.server.Requests())

	refused := f.connection(t, connection.GrantClientCredentials, func(app *connection.App) { app.ClientSecret = "wrong-secret" })
	err = f.engine.Fetch(t.Context(), refused)
	require.ErrorIs(t, err, connect.ErrFetchFailed)
	st = f.state(t, refused)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Contains(t, st.StatusReason, "invalid_client")
	assert.NotContains(t, st.StatusReason, "wrong-secret")
}

// A client_credentials connection has no refresh token to reconnect, so a
// client that the server refuses at expiry makes the app invalid, and the
// connection keeps its status.
func TestClientCredentialsRefusedAtExpiry(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantClientCredentials)
	require.NoError(t, f.engine.Fetch(t.Context(), conn))
	_, err := f.store.UpdateApp(t.Context(), conn.App, func(app *connection.App) error {
		app.ClientSecret = "rotated-elsewhere"
		return nil
	})
	require.NoError(t, err)

	f.expire(t, conn)
	_, _, err = f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.ErrorIs(t, err, broker.ErrNeedsAttention)
	app, err := f.store.GetApp(t.Context(), conn.App)
	require.NoError(t, err)
	assert.Equal(t, connection.AppStatusInvalid, app.Status)
	assert.Equal(t, connection.TokenStatusConnected, f.state(t, conn).Status)
}

// Removing a connection revokes its refresh token at the app's revoke URL.
// An app without one revokes nothing and reports no revocation.
func TestRemoveRevokes(t *testing.T) {
	t.Parallel()
	for _, withRevokeURL := range []bool{true, false} {
		f := newFixture(t, oauth2test.Options{ExpiresIn: 3600}, func(app *connection.App) {
			if !withRevokeURL {
				app.Endpoints.Revoke = ""
			}
		})
		conn := f.connection(t, connection.GrantAuthorizationCode)
		auth, err := f.engine.Start(t.Context(), conn, paste)
		require.NoError(t, err)
		_, err = f.engine.Complete(t.Context(), conn, f.callback(t, auth))
		require.NoError(t, err)
		require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))
		live := f.state(t, conn).RefreshToken

		require.NoError(t, f.engine.Remove(t.Context(), conn))
		if withRevokeURL {
			assert.Equal(t, []string{live}, f.server.Revoked())
			assert.Equal(t, []connect.Revocation{{Connection: conn.Key(), ConnectionID: conn.ID, App: conn.App, Token: connect.RevokedLive}}, f.revocations.list())
		} else {
			assert.Empty(t, f.server.Revoked())
			assert.Empty(t, f.revocations.list())
		}
	}
}

type fixture struct {
	server      *oauth2test.Server
	store       connection.Store
	engine      *connect.Engine
	tokens      *broker.Broker
	revocations *revocations
	appOpts     []func(*connection.App)
	created     int
}

// newFixture returns an engine with the generic provider and a server
// with opts' auth style, ID claims, and lifetime. Each connection gets a
// desktop app on that server, changed by appOpts.
func newFixture(t *testing.T, opts oauth2test.Options, appOpts ...func(*connection.App)) *fixture {
	t.Helper()
	opts.ClientID, opts.ClientSecret = clientID, clientSecret
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	tokens, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	f := &fixture{server: oauth2test.New(t, opts), store: store, tokens: tokens, revocations: &revocations{}, appOpts: appOpts}
	f.engine, err = connect.New(connect.Config{
		Store:     store,
		Locks:     stores.ConnectionLocks(),
		Providers: map[connection.Provider]connect.Provider{connection.ProviderOAuth2: generic.New()},
		Encryptor: enc,
		Tokens:    tokens,
		OnRevoke:  f.revocations.add,
	})
	require.NoError(t, err)
	return f
}

// connection creates a connection of grant, asking for read and write, on
// a new app.
func (f *fixture) connection(t *testing.T, grant connection.Grant, appOpts ...func(*connection.App)) *connection.Connection {
	t.Helper()
	f.created++
	app := &connection.App{
		Name: "server", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: clientID, ClientSecret: clientSecret, ClientType: connection.ClientTypeDesktop,
		Endpoints: &connection.Endpoints{
			Authorize: f.server.AuthorizeURL(),
			Token:     f.server.TokenURL(),
			Revoke:    f.server.RevokeURL(),
		},
	}
	for _, opt := range append(f.appOpts, appOpts...) {
		opt(app)
	}
	created, err := f.store.CreateApp(t.Context(), app)
	require.NoError(t, err)
	conn, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "work-" + string(rune('a'+f.created)), Provider: connection.ProviderOAuth2,
		App: created.ID, Grant: grant, Scopes: []string{"read", "write"}, BoundHosts: []string{"api.example.com"},
	})
	require.NoError(t, err)
	return conn
}

// callback consents at the server and returns the redirect it lands on.
func (f *fixture) callback(t *testing.T, auth *connect.Authorization) connect.CallbackParams {
	t.Helper()
	landed, err := url.Parse(f.server.Consent(t, auth.URL))
	require.NoError(t, err)
	q := landed.Query()
	return connect.CallbackParams{State: q.Get("state"), Code: q.Get("code"), Error: q.Get("error")}
}

// expire makes conn's live access token expired.
func (f *fixture) expire(t *testing.T, conn *connection.Connection) {
	t.Helper()
	_, err := f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		at := st.AccessTokens[""]
		at.ExpiresAt = time.Now().Add(-time.Minute)
		st.AccessTokens[""] = at
		return nil
	})
	require.NoError(t, err)
}

func (f *fixture) state(t *testing.T, conn *connection.Connection) *connection.TokenState {
	t.Helper()
	st, err := f.store.TokenState(t.Context(), conn)
	require.NoError(t, err)
	return st
}

type revocations struct {
	mu   sync.Mutex
	revs []connect.Revocation
}

func (r *revocations) add(_ context.Context, rev connect.Revocation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revs = append(r.revs, rev)
}

func (r *revocations) list() []connect.Revocation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revs
}
