// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package generic_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/generic"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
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
// confirmed without one. The exchange sends the secret as the app's token
// auth says, and the server takes it only that way.
func TestConnect(t *testing.T) {
	t.Parallel()
	verified := map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true}
	tests := []struct {
		name        string
		auth        connection.TokenAuth
		claims      map[string]any
		disablePKCE bool
		serverAuth  oauth2test.AuthStyle
		wantAccount string
		wantID      string
		wantFailure string
	}{
		{name: "PKCE", claims: verified, wantAccount: "user@example.com", wantID: "sub-1"},
		{name: "PKCEOff", auth: connection.TokenAuthPost, claims: verified, disablePKCE: true, wantAccount: "user@example.com", wantID: "sub-1"},
		{name: "NoIDToken"},
		{name: "OtherAudience", claims: map[string]any{"sub": "sub-1", "aud": "other"}, wantFailure: "another client"},
		// A server that refuses HTTP Basic answers invalid_client, and the
		// failure names the other way to send the secret.
		{name: "WrongTokenAuth", serverAuth: oauth2test.AuthForm, wantFailure: "set the app's token_auth to client_secret_post"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			style := cmp.Or(tt.serverAuth, serverAuth(tt.auth))
			f := newFixture(t, oauth2test.Options{Auth: style, IDClaims: tt.claims, ExpiresIn: 3600}, func(app *connection.App) {
				app.DisablePKCE = tt.disablePKCE
				app.TokenAuth = tt.auth
			})
			conn := f.connection(t, connection.GrantAuthorizationCode)

			auth, err := f.engine.Start(t.Context(), conn, paste)
			require.NoError(t, err)
			u, err := url.Parse(auth.URL)
			require.NoError(t, err)
			assert.Equal(t, !tt.disablePKCE, u.Query().Has("code_challenge"))
			assert.Equal(t, "read write", u.Query().Get("scope"))

			_, err = f.engine.Complete(t.Context(), conn, f.callback(t, auth))
			if tt.wantFailure != "" {
				require.ErrorIs(t, err, connect.ErrConsentFailed)
				assert.ErrorContains(t, err, tt.wantFailure)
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

// An authorization URL carries the app's authorization parameters. One on
// accounts.google.com also asks for offline access and consent, so Google
// returns a refresh token on every connect, unless the app sets its own
// value; another server gets nothing beyond what the app sets. A name in
// the authorization URL's own query keeps that value and is sent once.
func TestAuthorizationParams(t *testing.T) {
	t.Parallel()
	const googleAuthorize = "https://accounts.google.com/o/oauth2/v2/auth"
	tests := []struct {
		name      string
		authorize string
		params    map[string]string
		want      map[string]string
	}{
		{name: "OtherServer", want: map[string]string{"access_type": "", "prompt": ""}},
		{
			name:   "AppParams",
			params: map[string]string{"audience": "https://api.example.com", "prompt": "login"},
			want:   map[string]string{"audience": "https://api.example.com", "prompt": "login", "access_type": ""},
		},
		{name: "Google", authorize: googleAuthorize, want: map[string]string{"access_type": "offline", "prompt": "consent"}},
		{
			name: "GoogleAppWins", authorize: googleAuthorize,
			params: map[string]string{"prompt": "select_account", "hd": "example.com"},
			want:   map[string]string{"access_type": "offline", "prompt": "select_account", "hd": "example.com"},
		},
		{
			name: "AuthorizeURLQueryWins", authorize: googleAuthorize + "?access_type=online&prompt=none",
			params: map[string]string{"prompt": "login"},
			want:   map[string]string{"access_type": "online", "prompt": "none"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, oauth2test.Options{})
			conn := f.connection(t, connection.GrantAuthorizationCode, func(app *connection.App) {
				app.Endpoints.Authorize = cmp.Or(tt.authorize, app.Endpoints.Authorize)
				app.AuthorizationParams = tt.params
			})

			auth, err := f.engine.Start(t.Context(), conn, paste)

			require.NoError(t, err)
			u, err := url.Parse(auth.URL)
			require.NoError(t, err)
			// Each parameter is sent once, or not at all for an empty want.
			for key, want := range tt.want {
				var values []string
				if want != "" {
					values = []string{want}
				}
				assert.Equal(t, values, u.Query()[key], key)
			}
			assert.Equal(t, clientID, u.Query().Get("client_id"))
			assert.Equal(t, "read write", u.Query().Get("scope"))
		})
	}
}

// A device code connection of a public client gets its user code at the
// start, and the server's poll receives the tokens once the user approves
// on another device. The account comes from the ID token, and the tokens
// go live on the starter's confirm. A user who denies fails the session
// with access_denied. Neither the start nor the session shows the device
// code.
func TestDeviceCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		approve bool
	}{
		{name: "Approved", approve: true},
		{name: "Denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, oauth2test.Options{})
			server := oauth2test.New(t, oauth2test.Options{
				ClientID: clientID, ExpiresIn: 3600,
				IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true},
			})
			conn := f.connection(t, connection.GrantDeviceCode, func(app *connection.App) {
				app.ClientSecret, app.ClientType = "", connection.ClientTypePublic
				app.Endpoints = &connection.Endpoints{Token: server.TokenURL(), Device: server.DeviceURL()}
			})

			auth, err := f.engine.Start(t.Context(), conn, connect.StartOptions{
				User: starter, Redirect: connect.RedirectOptions{Mode: connect.RedirectDeviceCode},
			})
			require.NoError(t, err)
			assert.Equal(t, server.URL+"/activate", auth.VerificationURI)
			assert.Equal(t, server.URL+"/activate?user_code="+auth.UserCode, auth.URL)
			assert.NotContains(t, fmt.Sprintf("%+v", *auth), "dc-")
			server.AnswerDevice(t, auth.UserCode, tt.approve)

			var status connect.SessionStatus
			require.Eventually(t, func() bool {
				status, err = f.engine.Session(t.Context(), conn, auth.SessionID)
				return err == nil && status.Phase != connect.PhaseWaiting
			}, 20*time.Second, 20*time.Millisecond)
			if !tt.approve {
				assert.Equal(t, connect.PhaseFailed, status.Phase)
				assert.Contains(t, status.Reason, "access_denied")
				return
			}
			require.Equal(t, connect.PhaseConfirm, status.Phase, status.Reason)
			assert.Equal(t, "user@example.com", status.Account)
			require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))
			st := f.state(t, conn)
			assert.Equal(t, connection.TokenStatusConnected, st.Status)
			assert.Equal(t, "sub-1", st.AccountID)
			assert.NotEmpty(t, st.RefreshToken)
			requests := server.Requests()
			assert.Equal(t, "urn:ietf:params:oauth:grant-type:device_code", requests[len(requests)-1].GrantType)
		})
	}
}

// A device authorization URL that never answers fails at the context's
// deadline, so a start that waits on it ends.
func TestDeviceAuthDeadline(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	// Cleanups run last first, so the handler returns before Close waits
	// for it.
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	cfg := &oauth2.Config{ClientID: clientID, Endpoint: oauth2.Endpoint{DeviceAuthURL: srv.URL, TokenURL: srv.URL}}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := generic.New().DeviceAuth(ctx, cfg)
		done <- err
	}()
	select {
	case err := <-done:
		assert.Error(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the device authorization request outlived its deadline")
	}
}

// A device authorization response of JSON null holds no device code, and
// fails without a panic.
func TestDeviceAuthNull(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
	}))
	t.Cleanup(srv.Close)
	cfg := &oauth2.Config{ClientID: clientID, Endpoint: oauth2.Endpoint{DeviceAuthURL: srv.URL, TokenURL: srv.URL}}

	auth, err := generic.New().DeviceAuth(t.Context(), cfg)
	require.NoError(t, err)
	assert.Empty(t, auth.DeviceCode)
}

// A poll that fails on a server error, a refused connection, or a body
// that stops arriving may pass. One answered without an access token, or
// whose server's certificate fails verification, cannot, and its error
// says why.
func TestDeviceTokenTransient(t *testing.T) {
	t.Parallel()
	answer := func(status int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte("{}"))
		})
	}
	tests := []struct {
		name string
		// server returns the token URL to poll.
		server        func(t *testing.T) string
		wantTransient bool
		wantErr       string
	}{
		{name: "ServerError", wantTransient: true, server: func(t *testing.T) string {
			srv := httptest.NewServer(answer(http.StatusServiceUnavailable))
			t.Cleanup(srv.Close)
			return srv.URL
		}},
		{name: "Refused", wantTransient: true, server: func(*testing.T) string {
			return "http://" + nettest.RefusedAddr
		}},
		{name: "NoAccessToken", wantErr: "no access token", server: func(t *testing.T) string {
			srv := httptest.NewServer(answer(http.StatusOK))
			t.Cleanup(srv.Close)
			return srv.URL
		}},
		{name: "UntrustedCertificate", wantErr: "certificate", server: func(t *testing.T) string {
			srv := httptest.NewTLSServer(answer(http.StatusOK))
			t.Cleanup(srv.Close)
			return srv.URL
		}},
		// The body stops after the headers, so the read of it times out.
		{name: "StalledBody", wantTransient: true, server: func(t *testing.T) string {
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-release
			}))
			// Cleanups run last first, so the handler returns before Close
			// waits for it.
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			return srv.URL
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &oauth2.Config{ClientID: clientID, Endpoint: oauth2.Endpoint{TokenURL: tt.server(t)}}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			_, err := generic.New().DeviceToken(ctx, cfg, "dc")
			require.Error(t, err)
			assert.Equal(t, tt.wantTransient, errors.Is(err, connect.ErrTransient))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

// The broker refreshes an oauth2 connection at the app's token URL, sending
// the secret the way the exchange did, and keeps the refresh token that the
// server rotated, so the next refresh succeeds.
func TestRefreshKeepsRotatedToken(t *testing.T) {
	t.Parallel()
	for _, auth := range []connection.TokenAuth{connection.TokenAuthBasic, connection.TokenAuthPost} {
		f := newFixture(t, oauth2test.Options{Auth: serverAuth(auth), ExpiresIn: 3600}, func(app *connection.App) {
			app.TokenAuth = auth
		})
		conn := f.connection(t, connection.GrantAuthorizationCode)
		f.signIn(t, conn)

		var refreshTokens []string
		for range 2 {
			f.expire(t, conn)
			token, _, err := f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
			require.NoError(t, err, auth)
			st := f.state(t, conn)
			assert.Equal(t, st.AccessTokens[""].Token, token)
			refreshTokens = append(refreshTokens, st.RefreshToken)
		}
		assert.NotEqual(t, refreshTokens[0], refreshTokens[1])
		for _, r := range f.server.Requests()[1:] {
			assert.Equal(t, oauth2test.Request{GrantType: "refresh_token", Basic: auth == connection.TokenAuthBasic}, r)
		}
	}
}

// A refresh token that the server refuses needs this connection's
// reconnect. The app and its other connections stay as they are.
func TestRefusedRefreshNeedsReconnect(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantAuthorizationCode)
	f.signIn(t, conn)
	_, err := f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.RefreshToken = "rt-unknown"
		return nil
	})
	require.NoError(t, err)

	f.expire(t, conn)
	_, _, err = f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.ErrorIs(t, err, broker.ErrNeedsAttention)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, f.state(t, conn).Status)
	app, err := f.store.GetApp(t.Context(), conn.App)
	require.NoError(t, err)
	assert.Equal(t, connection.AppStatusOK, app.Status)
}

// A client_credentials connection fetches its token at create, with no
// session and no refresh token, and the broker fetches a new one at its
// expiry. A fetch that the server refuses leaves the connection pending
// with the provider's error, which hides the secret that the server quoted.
func TestClientCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{Auth: oauth2test.AuthForm, ExpiresIn: 3600}, func(app *connection.App) {
		app.TokenAuth = connection.TokenAuthPost
	})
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
	assert.NotContains(t, err.Error(), "wrong-secret")
	st = f.state(t, refused)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Contains(t, st.StatusReason, "invalid_client")
	assert.Contains(t, st.StatusReason, "[redacted]")
	assert.NotContains(t, st.StatusReason, "wrong-secret")
}

// A run holds the connection record it read at its start. When the
// scopes changed since, the broker fetches a token for the stored scopes,
// not the run's, and records them as granted.
func TestClientCredentialsUsesStoredScopes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantClientCredentials)
	require.NoError(t, f.engine.Fetch(t.Context(), conn))
	_, err := f.store.Update(t.Context(), conn.Key(), func(c *connection.Connection) error {
		c.Scopes = []string{"read"}
		return nil
	})
	require.NoError(t, err)

	f.expire(t, conn)
	_, _, err = f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.NoError(t, err)
	requests := f.server.Requests()
	assert.Equal(t, "read", requests[len(requests)-1].Scope)
	assert.Equal(t, []string{"read"}, f.state(t, conn).GrantedScopes)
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

// A failed fetch's error, which the API returns and audits, holds at most
// a bounded part of the provider's error, and still matches its cause.
func TestFetchErrorBounded(t *testing.T) {
	t.Parallel()
	refusing := refusingServer(t, "invalid_scope", strings.Repeat("x", 100_000))
	f := newFixture(t, oauth2test.Options{})
	conn := f.connection(t, connection.GrantClientCredentials, func(app *connection.App) {
		app.Endpoints.Token = refusing
	})

	err := f.engine.Fetch(t.Context(), conn)
	require.ErrorIs(t, err, connect.ErrFetchFailed)
	assert.Contains(t, err.Error(), "invalid_scope")
	assert.Less(t, len(err.Error()), 1024)

	// A fetch that never reached the provider is not its refusal.
	require.NoError(t, f.store.DeleteApp(t.Context(), conn.App))
	err = f.engine.Fetch(t.Context(), conn)
	require.ErrorIs(t, err, connection.ErrAppNotFound)
	assert.NotErrorIs(t, err, connect.ErrFetchFailed)
}

// How the client sends its secret is part of its credentials: a server
// that refuses the way an admin set makes the app invalid, and setting the
// way back makes it ok, with no change of secret.
func TestTokenAuthChangeRestoresApp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{Auth: oauth2test.AuthForm, ExpiresIn: 3600}, func(app *connection.App) {
		app.TokenAuth = connection.TokenAuthPost
	})
	conn := f.connection(t, connection.GrantClientCredentials)
	require.NoError(t, f.engine.Fetch(t.Context(), conn))
	setTokenAuth := func(auth connection.TokenAuth) connection.AppStatus {
		app, err := f.store.UpdateApp(t.Context(), conn.App, func(app *connection.App) error {
			app.TokenAuth = auth
			return nil
		})
		require.NoError(t, err)
		return app.Status
	}

	setTokenAuth(connection.TokenAuthBasic)
	f.expire(t, conn)
	_, _, err := f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.ErrorIs(t, err, broker.ErrNeedsAttention)

	assert.Equal(t, connection.AppStatusOK, setTokenAuth(connection.TokenAuthPost))
	_, _, err = f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.NoError(t, err)
}

// The token URL is part of the client's credentials too: a server that
// refuses the client makes the app invalid, and pointing the app back at
// the right one makes it ok, with no change of secret.
func TestTokenURLChangeRestoresApp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600})
	conn := f.connection(t, connection.GrantClientCredentials)
	require.NoError(t, f.engine.Fetch(t.Context(), conn))
	setTokenURL := func(tokenURL string) connection.AppStatus {
		app, err := f.store.UpdateApp(t.Context(), conn.App, func(app *connection.App) error {
			app.Endpoints = &connection.Endpoints{Token: tokenURL}
			return nil
		})
		require.NoError(t, err)
		return app.Status
	}

	setTokenURL(refusingServer(t, "invalid_client", "unknown client"))
	f.expire(t, conn)
	_, _, err := f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.ErrorIs(t, err, broker.ErrNeedsAttention)

	assert.Equal(t, connection.AppStatusOK, setTokenURL(f.server.TokenURL()))
	_, _, err = f.tokens.Token(t.Context(), conn, "", broker.StepMinTTL)
	require.NoError(t, err)
}

// refusingServer returns the URL of a token endpoint that refuses every
// request with code and description.
func refusingServer(t *testing.T, code, description string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Removing a connection whose server names no account revokes its refresh
// token at the app's revoke URL, unless another connection of the same
// client holds a refresh token without an account, which may be of the
// same grant. A pending connection, a client_credentials one, and one on
// another server with the same client ID hold no such token. An app
// without a revoke URL revokes nothing and reports no revocation.
func TestRemoveRevokes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		noRevokeURL bool
		sibling     func(t *testing.T, f *fixture)
		wantRevoked bool
	}{
		{name: "Alone", wantRevoked: true},
		{name: "NoRevokeURL", noRevokeURL: true},
		{name: "PendingSibling", wantRevoked: true, sibling: func(t *testing.T, f *fixture) {
			f.connection(t, connection.GrantAuthorizationCode)
		}},
		{name: "ClientCredentialsSibling", wantRevoked: true, sibling: func(t *testing.T, f *fixture) {
			require.NoError(t, f.engine.Fetch(t.Context(), f.connection(t, connection.GrantClientCredentials)))
		}},
		{name: "OtherServerSibling", wantRevoked: true, sibling: func(t *testing.T, f *fixture) {
			other := oauth2test.New(t, oauth2test.Options{ClientID: clientID, ClientSecret: clientSecret, ExpiresIn: 3600})
			f.signIn(t, f.connection(t, connection.GrantAuthorizationCode, func(app *connection.App) {
				app.Endpoints = &connection.Endpoints{Authorize: other.AuthorizeURL(), Token: other.TokenURL(), Revoke: other.RevokeURL()}
			}))
		}},
		{name: "ConnectedSibling", sibling: func(t *testing.T, f *fixture) {
			f.signIn(t, f.connection(t, connection.GrantAuthorizationCode))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, oauth2test.Options{ExpiresIn: 3600}, func(app *connection.App) {
				if tt.noRevokeURL {
					app.Endpoints.Revoke = ""
				}
			})
			conn := f.connection(t, connection.GrantAuthorizationCode)
			f.signIn(t, conn)
			live := f.state(t, conn).RefreshToken
			if tt.sibling != nil {
				tt.sibling(t, f)
			}

			require.NoError(t, f.engine.Remove(t.Context(), conn))
			if tt.wantRevoked {
				assert.Equal(t, []string{live}, f.server.Revoked())
				assert.Equal(t, []connect.Revocation{{Connection: conn.Key(), ConnectionID: conn.ID, App: conn.App, Token: connect.RevokedLive}}, f.revocations.list())
			} else {
				assert.Empty(t, f.server.Revoked())
				assert.Empty(t, f.revocations.list())
			}
		})
	}
}

// A fetch that read the old scopes and a rescope for new ones never leave
// a token of the old scopes: the rescope waits for the fetch to end, then
// replaces its token. The server holds the fetch's answer until the
// rescope waits for the lock, or has ended without waiting.
func TestRescopeRacesFetch(t *testing.T) {
	t.Parallel()
	held, release := make(chan struct{}, 1), make(chan struct{})
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600, OnToken: func(r oauth2test.Request) {
		if r.Scope == "read write" {
			held <- struct{}{}
			<-release
		}
	}})
	conn := f.connection(t, connection.GrantClientCredentials)
	fetched := make(chan error, 1)
	go func() { fetched <- f.engine.Fetch(t.Context(), conn) }()
	<-held

	narrowed, err := f.store.Update(t.Context(), conn.Key(), func(c *connection.Connection) error {
		c.Scopes = []string{"read"}
		return nil
	})
	require.NoError(t, err)
	rescoped := make(chan error, 1)
	go func() { rescoped <- f.engine.Rescope(t.Context(), narrowed) }()
	select {
	case <-f.lockWaits:
	case err := <-rescoped:
		rescoped <- err
	}
	close(release)
	require.NoError(t, <-fetched)
	require.NoError(t, <-rescoped)

	st := f.state(t, conn)
	assert.Equal(t, []string{"read"}, st.GrantedScopes)
	requests := f.server.Requests()
	assert.Equal(t, "read", requests[len(requests)-1].Scope)
}

// An import makes a connection from a refresh token with no consent: the
// one fetch reads the account from the server's ID token, and the rotated
// token goes live. The imported token stays held after the rotation, so a
// second import of it is refused, as is one of the rotated token. A token
// the server refuses fails the import. A refused import stores nothing,
// and no error shows the token.
func TestImport(t *testing.T) {
	t.Parallel()
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600, IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com"}})
	source := f.connection(t, connection.GrantAuthorizationCode)
	given := f.server.Grant()
	imported := func(name, refreshToken string) (*connect.ImportResult, error) {
		return f.importAs(t, source.App, name, refreshToken)
	}

	result, err := imported("mail", given)
	require.NoError(t, err)
	st := f.state(t, result.Connection)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(1), st.Generation)
	assert.Equal(t, "user@example.com", st.Account)
	assert.Equal(t, "sub-1", st.AccountID)
	assert.Equal(t, []string{"read", "write"}, st.GrantedScopes)
	assert.NotEmpty(t, st.RefreshToken)
	assert.NotEqual(t, given, st.RefreshToken)
	requests := f.server.Requests()
	assert.Equal(t, "refresh_token", requests[len(requests)-1].GrantType)

	for name, refreshToken := range map[string]string{"again": given, "rotated": st.RefreshToken, "refused": "rt-unknown"} {
		_, err := imported(name, refreshToken)
		if name == "refused" {
			require.ErrorIs(t, err, connect.ErrFetchFailed)
			assert.Contains(t, err.Error(), "invalid_grant")
		} else {
			require.ErrorIs(t, err, connect.ErrTokenHeld, name)
		}
		assert.NotContains(t, err.Error(), refreshToken)
		_, err = f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: name})
		require.ErrorIs(t, err, connection.ErrNotFound, name)
	}
}

// Two imports of one name wait for each other, and the one that waits
// finds the name taken before its token reaches the server, so its token
// is not spent and still imports under another name. The server holds the
// first import's fetch until the second has started.
func TestImportSameName(t *testing.T) {
	t.Parallel()
	held, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	f := newFixture(t, oauth2test.Options{ExpiresIn: 3600, OnToken: func(oauth2test.Request) {
		once.Do(func() {
			held <- struct{}{}
			<-release
		})
	}})
	app := f.connection(t, connection.GrantAuthorizationCode).App
	first, second := f.server.Grant(), f.server.Grant()
	done := make(chan error, 1)
	go func() {
		_, err := f.importAs(t, app, "mail", first)
		done <- err
	}()
	<-held
	waited := make(chan error, 1)
	go func() {
		_, err := f.importAs(t, app, "mail", second)
		waited <- err
	}()
	close(release)

	require.NoError(t, <-done)
	require.ErrorIs(t, <-waited, connection.ErrAlreadyExists)
	assert.Len(t, f.server.Requests(), 1)
	_, err := f.importAs(t, app, "other", second)
	require.NoError(t, err)
}

// importAs imports refreshToken into a new connection named name on app,
// refusing a name that the store already holds.
func (f *fixture) importAs(t *testing.T, app, name, refreshToken string) (*connect.ImportResult, error) {
	t.Helper()
	conn := &connection.Connection{
		Workspace: "ops", Name: name, Provider: connection.ProviderOAuth2, App: app,
		Grant: connection.GrantAuthorizationCode, Scopes: []string{"read", "write"}, BoundHosts: []string{"api.example.com"},
	}
	precheck := func(ctx context.Context) error {
		if _, err := f.store.Get(ctx, conn.Key()); err == nil {
			return connection.ErrAlreadyExists
		}
		return nil
	}
	return f.engine.Import(t.Context(), conn, refreshToken, precheck, func(ctx context.Context) (*connection.Connection, error) {
		return f.store.Create(ctx, conn)
	})
}

type fixture struct {
	server      *oauth2test.Server
	store       connection.Store
	engine      *connect.Engine
	tokens      *broker.Broker
	revocations *revocations
	// lockWaits receives when the engine waits for a connection's lock.
	lockWaits chan struct{}
	appOpts   []func(*connection.App)
	created   int
}

// newFixture returns an engine with the generic provider and a server
// with opts' auth style, ID claims, and lifetime. Each connection is in
// namespace ops and gets a desktop app on that server, changed by appOpts.
func newFixture(t *testing.T, opts oauth2test.Options, appOpts ...func(*connection.App)) *fixture {
	t.Helper()
	opts.ClientID, opts.ClientSecret = clientID, clientSecret
	dataDir := t.TempDir()
	_, err := namespaceregistry.New(dataDir).Create(t.Context(), namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}})
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	tokens, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	f := &fixture{
		server: oauth2test.New(t, opts), store: store, tokens: tokens, revocations: &revocations{},
		lockWaits: make(chan struct{}, 1), appOpts: appOpts,
	}
	f.engine, err = connect.New(connect.Config{
		Store:     store,
		Locks:     waitingLocks{Locks: stores.ConnectionLocks(), waits: f.lockWaits},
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

// signIn connects conn through paste mode and confirms the session.
func (f *fixture) signIn(t *testing.T, conn *connection.Connection) {
	t.Helper()
	auth, err := f.engine.Start(t.Context(), conn, paste)
	require.NoError(t, err)
	_, err = f.engine.Complete(t.Context(), conn, f.callback(t, auth))
	require.NoError(t, err)
	require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))
}

// serverAuth returns the server's auth style that takes only what an app
// set to auth sends.
func serverAuth(auth connection.TokenAuth) oauth2test.AuthStyle {
	if auth == connection.TokenAuthPost {
		return oauth2test.AuthForm
	}
	return oauth2test.AuthBasic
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

// waitingLocks are connection locks that report each wait for a lock that
// another holder has.
type waitingLocks struct {
	connection.Locks
	waits chan struct{}
}

func (l waitingLocks) WaitUnlocked(ctx context.Context, key connection.Key) error {
	select {
	case l.waits <- struct{}{}:
	default:
	}
	return l.Locks.WaitUnlocked(ctx, key)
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
