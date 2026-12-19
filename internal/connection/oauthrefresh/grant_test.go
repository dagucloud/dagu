// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package oauthrefresh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// tokenEndpoint records refresh requests and answers them from respond.
type tokenEndpoint struct {
	mu       sync.Mutex
	requests []url.Values
	respond  func(form url.Values) (int, map[string]any)
}

func (e *tokenEndpoint) start(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		e.mu.Lock()
		e.requests = append(e.requests, r.PostForm)
		e.mu.Unlock()
		status, body := e.respond(r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestGrantRefresh(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{respond: func(form url.Values) (int, map[string]any) {
		return http.StatusOK, map[string]any{
			"access_token":  "access-for-" + form.Get("refresh_token"),
			"refresh_token": "rotated",
			"token_type":    "Bearer",
			"expires_in":    3600,
		}
	}}
	grant := Grant{
		TokenURL:     endpoint.start(t),
		ClientID:     "client",
		RefreshToken: "configured",
		Scopes:       []string{"https://outlook.office.com/.default", "offline_access"},
	}

	token, err := grant.Refresh(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, "access-for-configured", token.AccessToken)
	assert.WithinDuration(t, time.Now().Add(time.Hour), token.Expiry, time.Minute)

	// The next refresh uses the rotated token the provider returned.
	token, err = grant.Refresh(context.Background(), &oauth2.Token{RefreshToken: token.RefreshToken})
	require.NoError(t, err)
	assert.Equal(t, "access-for-rotated", token.AccessToken)

	require.Len(t, endpoint.requests, 2)
	first := endpoint.requests[0]
	assert.Equal(t, "refresh_token", first.Get("grant_type"))
	assert.Equal(t, "client", first.Get("client_id"))
	assert.Equal(t, "https://outlook.office.com/.default offline_access", first.Get("scope"))
	assert.False(t, first.Has("client_secret"), "a public client sends no secret")
}

func TestGrantRefreshInvalidGrant(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{respond: func(url.Values) (int, map[string]any) {
		return http.StatusBadRequest, map[string]any{
			"error":             "invalid_grant",
			"error_description": "AADSTS70000: The refresh token has expired.\r\nTrace ID: abc",
		}
	}}
	grant := Grant{TokenURL: endpoint.start(t), ClientID: "client", ClientSecret: "secret", RefreshToken: "revoked"}

	_, err := grant.Refresh(context.Background(), nil)
	var tokenErr *TokenError
	require.ErrorAs(t, err, &tokenErr)
	assert.Equal(t, "invalid_grant", tokenErr.Code)
	assert.Equal(t, "AADSTS70000: The refresh token has expired.", tokenErr.Description)
	assert.NotContains(t, err.Error(), "revoked", "errors never echo the refresh token")

	require.Len(t, endpoint.requests, 1)
	assert.Equal(t, "secret", endpoint.requests[0].Get("client_secret"))
	assert.False(t, endpoint.requests[0].Has("scope"))
}

// A token endpoint's redirect is not followed, so a 307 never sends the
// form, with the secret and refresh token, to the redirect target. This is
// what the mail refreshes and the broker get from every Grant.
func TestGrantFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(target.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	grant := Grant{TokenURL: redirecting.URL, ClientID: "client", ClientSecret: "secret", RefreshToken: "rt"}

	_, err := grant.Refresh(context.Background(), nil)
	require.ErrorContains(t, err, "status 307")
	require.ErrorContains(t, grant.Revoke(context.Background(), redirecting.URL, "rt", "refresh_token"), "status 307")
	assert.Zero(t, reached.Load())
}

// Closing http.DefaultTransport's idle connections, as httptest.Server.Close
// does, must not touch the token client's connections. Not parallel: it
// resets the shared default transport.
func TestGrantSurvivesDefaultTransportReset(t *testing.T) {
	var mu sync.Mutex
	var addrs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"access_token":"a","token_type":"Bearer"}`)
	}))
	t.Cleanup(server.Close)
	grant := Grant{TokenURL: server.URL, ClientID: "client", RefreshToken: "rt"}

	_, err := grant.Refresh(context.Background(), nil)
	require.NoError(t, err)
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	_, err = grant.Refresh(context.Background(), nil)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, addrs, 2)
	assert.Equal(t, addrs[0], addrs[1])
}

// The client sends its credentials one way only, with no second request
// another way: with HTTP Basic when BasicAuth is set and it has a secret,
// and in the form otherwise. A public client sends only its ID.
func TestGrantClientAuth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		secret    string
		basic     bool
		wantBasic bool
	}{
		{name: "Basic", secret: "secret", basic: true, wantBasic: true},
		{name: "Form", secret: "secret"},
		{name: "Public", basic: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			type seen struct {
				basic      bool
				id, secret string
				form       url.Values
			}
			var requests []seen
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.NoError(t, r.ParseForm())
				id, secret, basic := r.BasicAuth()
				mu.Lock()
				requests = append(requests, seen{basic: basic, id: id, secret: secret, form: r.PostForm})
				mu.Unlock()
				// The server refuses every client, so a client that tried
				// another way after a refusal would send a second request.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			}))
			t.Cleanup(server.Close)
			grant := Grant{TokenURL: server.URL, ClientID: "client", ClientSecret: tt.secret, BasicAuth: tt.basic}

			_, err := grant.ClientCredentials(context.Background())
			var tokenErr *TokenError
			require.ErrorAs(t, err, &tokenErr)
			assert.Equal(t, "invalid_client", tokenErr.Code)
			require.Len(t, requests, 1)
			got := requests[0]
			assert.Equal(t, tt.wantBasic, got.basic)
			if tt.wantBasic {
				assert.Equal(t, "client", got.id)
				assert.Equal(t, tt.secret, got.secret)
				assert.False(t, got.form.Has("client_secret"))
				return
			}
			assert.Equal(t, "client", got.form.Get("client_id"))
			assert.Equal(t, tt.secret != "", got.form.Has("client_secret"))
		})
	}
}

// The client credentials grant issues no refresh token (RFC 6749, section
// 4.4.3), so one that a server sends anyway is dropped.
func TestGrantClientCredentialsDropsRefreshToken(t *testing.T) {
	t.Parallel()
	endpoint := &tokenEndpoint{respond: func(form url.Values) (int, map[string]any) {
		return http.StatusOK, map[string]any{
			"access_token": "at", "refresh_token": "unwanted", "expires_in": 3600, "scope": form.Get("scope"),
		}
	}}
	grant := Grant{TokenURL: endpoint.start(t), ClientID: "client", ClientSecret: "secret", Scopes: []string{"read"}}

	token, err := grant.ClientCredentials(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "at", token.AccessToken)
	assert.Empty(t, token.RefreshToken)
	assert.Equal(t, "read", token.Extra("scope"))
	assert.Equal(t, "client_credentials", endpoint.requests[0].Get("grant_type"))
}

// The device code grant sends the device code, and returns the ID token
// and the refresh token's lifetime with the tokens. An HTTP 200 without
// an access token is refused, and a server error without an OAuth error
// is a *StatusError.
func TestGrantDeviceCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		status     int
		body       map[string]any
		wantErr    string
		wantStatus int
	}{
		{name: "Tokens", status: http.StatusOK, body: map[string]any{
			"access_token": "at", "refresh_token": "rt", "id_token": "jwt", "refresh_token_expires_in": 604800,
		}},
		{name: "NoAccessToken", status: http.StatusOK, body: map[string]any{}, wantErr: "no access token"},
		{name: "ServerError", status: http.StatusBadGateway, body: map[string]any{}, wantStatus: http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			endpoint := &tokenEndpoint{respond: func(url.Values) (int, map[string]any) { return tt.status, tt.body }}
			grant := Grant{TokenURL: endpoint.start(t), ClientID: "client"}

			token, err := grant.DeviceCode(context.Background(), "dc")
			assert.Equal(t, deviceCodeGrantType, endpoint.requests[0].Get("grant_type"))
			assert.Equal(t, "dc", endpoint.requests[0].Get("device_code"))
			switch {
			case tt.wantErr != "":
				assert.ErrorContains(t, err, tt.wantErr)
			case tt.wantStatus != 0:
				se, ok := errors.AsType[*StatusError](err)
				require.True(t, ok, err)
				assert.Equal(t, tt.wantStatus, se.StatusCode)
			default:
				require.NoError(t, err)
				assert.Equal(t, "rt", token.RefreshToken)
				assert.Equal(t, "jwt", token.Extra("id_token"))
				assert.InDelta(t, 604800, token.Extra("refresh_token_expires_in"), 0)
			}
		})
	}
}

// A revocation succeeds only with HTTP 200. An OAuth error is a
// *TokenError, and any other answer a plain error.
func TestGrantRevoke(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    int
		body      map[string]any
		wantErr   bool
		wantToken bool
	}{
		{name: "Revoked", status: http.StatusOK},
		{name: "OAuthError", status: http.StatusBadRequest, body: map[string]any{"error": "unsupported_token_type"}, wantErr: true, wantToken: true},
		{name: "OtherAnswer", status: http.StatusServiceUnavailable, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			endpoint := &tokenEndpoint{respond: func(url.Values) (int, map[string]any) { return tt.status, tt.body }}
			grant := Grant{ClientID: "client", ClientSecret: "secret"}

			err := grant.Revoke(context.Background(), endpoint.start(t), "rt-1", "refresh_token")
			require.Len(t, endpoint.requests, 1)
			assert.Equal(t, "rt-1", endpoint.requests[0].Get("token"))
			assert.Equal(t, "refresh_token", endpoint.requests[0].Get("token_type_hint"))
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			var tokenErr *TokenError
			assert.Equal(t, tt.wantToken, errors.As(err, &tokenErr))
			assert.NotContains(t, err.Error(), "rt-1")
		})
	}
}

func TestGrantRequestOAuthErrorBeforeTokenDecode(t *testing.T) {
	t.Parallel()

	// An OAuth error payload whose unrelated fields have non-token JSON types
	// must still surface as *TokenError instead of falling back to *StatusError.
	endpoint := &tokenEndpoint{respond: func(url.Values) (int, map[string]any) {
		return http.StatusBadRequest, map[string]any{
			"error":             "invalid_grant",
			"error_description": "refresh token expired",
			"expires_in":        "0",
			"scope":             []string{"read"},
		}
	}}
	grant := Grant{TokenURL: endpoint.start(t), ClientID: "client", RefreshToken: "rt"}

	_, err := grant.Refresh(context.Background(), nil)
	var tokenErr *TokenError
	require.ErrorAs(t, err, &tokenErr)
	assert.Equal(t, "invalid_grant", tokenErr.Code)
	assert.Equal(t, "refresh token expired", tokenErr.Description)
}

func TestGrantRequestLargeExpiresInDoesNotOverflow(t *testing.T) {
	t.Parallel()

	// Values above math.MaxInt64/int64(time.Second) must not overflow
	// time.Duration multiplication into a past expiry.
	for _, expiresIn := range []int64{math.MaxInt64/int64(time.Second) + 1, math.MaxInt64} {
		endpoint := &tokenEndpoint{respond: func(url.Values) (int, map[string]any) {
			return http.StatusOK, map[string]any{
				"access_token": "at",
				"token_type":   "Bearer",
				"expires_in":   expiresIn,
			}
		}}
		grant := Grant{TokenURL: endpoint.start(t), ClientID: "client", RefreshToken: "rt"}

		before := time.Now()
		token, err := grant.Refresh(context.Background(), nil)
		require.NoError(t, err)
		assert.True(t, token.Expiry.After(before), "expires_in=%d wrapped expiry into the past: %v", expiresIn, token.Expiry)
		assert.True(t, token.Valid(), "expires_in=%d produced an invalid token", expiresIn)
	}
}
