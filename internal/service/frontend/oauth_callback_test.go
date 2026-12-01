// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
)

// A refused callback shows a fixed message, never the code or the state
// it was given, and the page may run only its own script. It wakes no
// attention reader, so a forged callback costs no read of the connections.
func TestOAuthCallbackRefusesUnknownState(t *testing.T) {
	t.Parallel()
	engine, _ := newCallbackEngine(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/callback?code=secret-code&state=forged-state", nil)
	completed := 0
	oauthCallbackHandler(engine, func() { completed++ }).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Zero(t, completed)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Contains(t, rec.Header().Get("Content-Security-Policy"), "default-src 'none'")
	assert.Contains(t, rec.Body.String(), callbackRefusedMessage)
	assert.Contains(t, rec.Body.String(), closePopupScript)
	assert.NotContains(t, rec.Body.String(), "secret-code")
	assert.NotContains(t, rec.Body.String(), "forged-state")
}

// A callback that completes its session runs completed once, which
// refreshes the connection attention for a first sign-in.
func TestOAuthCallbackRunsCompleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, connections := newCallbackEngine(t)
	app, err := connections.CreateApp(ctx, &connection.App{
		Name:         "Example",
		Provider:     connection.ProviderOAuth2,
		Kind:         connection.AppKindBYO,
		ClientID:     "client",
		ClientSecret: "secret",
		ClientType:   connection.ClientTypeWeb,
		Endpoints:    &connection.Endpoints{Token: callbackTokenURL},
	})
	require.NoError(t, err)
	conn, err := connections.Create(ctx, &connection.Connection{
		Workspace: "ops",
		Name:      "work",
		Provider:  connection.ProviderOAuth2,
		App:       app.ID,
		Grant:     connection.GrantAuthorizationCode,
		Scopes:    []string{"scope-a"},
		Services:  []connection.Service{{Name: "svc", Access: connection.AccessRead}},
	})
	require.NoError(t, err)
	auth, err := engine.Start(ctx, conn, connect.StartOptions{
		User:     "alice",
		Redirect: connect.RedirectOptions{PublicURL: "https://dagu.example.com"},
	})
	require.NoError(t, err)
	authURL, err := url.Parse(auth.URL)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	query := url.Values{"state": {authURL.Query().Get("state")}, "code": {"code"}}
	req := httptest.NewRequest(http.MethodGet, "/oauth/callback?"+query.Encode(), nil)
	completed := 0
	oauthCallbackHandler(engine, func() { completed++ }).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 1, completed)
}

// newCallbackEngine returns a connect engine on a fresh data directory,
// with callbackProvider for oauth2 connections, and its connection store.
func newCallbackEngine(t *testing.T) (*connect.Engine, connection.Store) {
	t.Helper()
	stores := persisfile.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	connections, err := stores.ConnectionStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	engine, err := connect.New(connect.Config{
		Store:     connections,
		Locks:     stores.ConnectionLocks(),
		Encryptor: enc,
		Providers: map[connection.Provider]connect.Provider{connection.ProviderOAuth2: callbackProvider{}},
	})
	require.NoError(t, err)
	return engine, connections
}

// callbackTokenURL is the token endpoint that an oauth2 app must name; no
// test request reaches it.
const callbackTokenURL = "https://provider.example/token"

// callbackProvider grants every consent without calling a provider.
type callbackProvider struct{}

func (callbackProvider) ParseClientFile([]byte, connect.RedirectOptions) (*connection.App, error) {
	return nil, errors.New("not supported")
}

func (callbackProvider) Endpoint(*connection.App) (oauth2.Endpoint, error) {
	return oauth2.Endpoint{AuthURL: "https://provider.example/authorize", TokenURL: callbackTokenURL}, nil
}

func (callbackProvider) AuthorizationParams(*connection.Connection) []oauth2.AuthCodeOption {
	return nil
}

func (callbackProvider) Exchange(context.Context, *oauth2.Config, *connection.Connection, string, ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: "at", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)}, nil
}

func (callbackProvider) Identity(context.Context, *connection.App, *oauth2.Token) (connect.Identity, error) {
	return connect.Identity{Account: "user@example.com", AccountID: "sub-1"}, nil
}

func (callbackProvider) Probe(_ context.Context, _ *connection.App, conn *connection.Connection, _ *oauth2.Token) []connection.Probe {
	probes := make([]connection.Probe, len(conn.Services))
	for i, svc := range conn.Services {
		probes[i] = connection.Probe{Service: svc.Name}
	}
	return probes
}
