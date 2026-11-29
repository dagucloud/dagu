// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

// An oauth2 app names its token URL, and each of its URLs is HTTPS or
// plain HTTP to a loopback address. PKCE is on unless the request turns
// it off, which only an oauth2 app may.
func TestCreateOAuth2App(t *testing.T) {
	f := newConnectionsFixture(t)
	tests := []struct {
		name       string
		endpoints  *apigen.OAuthAppEndpoints
		pkce       *bool
		provider   apigen.CreateOAuthAppRequestProvider
		wantStatus int
	}{
		{name: "HTTPS", endpoints: endpoints("https://auth.example.com"), pkce: new(false)},
		{name: "LoopbackHTTP", endpoints: endpoints("http://127.0.0.1:8080")},
		{name: "Localhost", endpoints: endpoints("http://localhost:8080")},
		{name: "PlainHTTP", endpoints: endpoints("http://auth.example.com"), wantStatus: http.StatusBadRequest},
		{name: "NoTokenURL", endpoints: &apigen.OAuthAppEndpoints{AuthorizeUrl: new("https://auth.example.com/authorize")}, wantStatus: http.StatusBadRequest},
		{name: "NoEndpoints", wantStatus: http.StatusBadRequest},
		{name: "PKCEOffForGoogle", provider: apigen.CreateOAuthAppRequestProviderGoogle, pkce: new(false), wantStatus: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := oauth2AppRequest(tt.endpoints)
			body.Pkce = tt.pkce
			if tt.provider != "" {
				body.Provider, body.Endpoints = tt.provider, nil
			}
			resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
			err = expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err)
			if tt.wantStatus != 0 {
				requireStatus(t, tt.wantStatus, err)
				return
			}
			require.NoError(t, err)
			app := resp.(apigen.CreateOAuthApp201JSONResponse)
			assert.Equal(t, tt.endpoints, app.Endpoints)
			assert.Equal(t, tt.pkce == nil, app.Pkce)
		})
	}
}

// A client_credentials connection needs admin, an oauth2 app with a secret,
// scopes, and bound hosts. It fetches its token at create, and fetches
// again on request, each time increasing the generation. A fetch that the
// server refuses leaves the connection pending with the provider's error,
// and the request to fetch again fails with 502. No response or audit
// entry holds the secret or a token.
func TestOAuth2ClientCredentials(t *testing.T) {
	f := newConnectionsFixture(t)
	admin := f.admin()
	server := oauth2test.New(t, oauth2test.Options{ClientID: "client-id", ClientSecret: testClientSecret, ExpiresIn: 3600})
	app := f.createOAuth2App(t, &apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL())}, testClientSecret)
	create := func(ctx context.Context, name string, change func(*apigen.CreateConnectionRequest)) (apigen.Connection, error) {
		body := &apigen.CreateConnectionRequest{
			Name: name, App: app.Id, Grant: new(apigen.CreateConnectionRequestGrantClientCredentials),
			Services: []apigen.ConnectionServiceRequest{}, Scopes: &[]string{"read"}, BoundHosts: &[]string{"api.example.com"},
		}
		if change != nil {
			change(body)
		}
		resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: body})
		if err := expectResponse[apigen.CreateConnection201JSONResponse](resp, err); err != nil {
			return apigen.Connection{}, err
		}
		return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse)), nil
	}

	manager := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleManager}}})
	_, err := create(manager, "work", nil)
	requireStatus(t, http.StatusForbidden, err)
	_, err = create(admin, "work", func(b *apigen.CreateConnectionRequest) { b.BoundHosts = nil })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create(admin, "work", func(b *apigen.CreateConnectionRequest) { b.Scopes = nil })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create(admin, "work", func(b *apigen.CreateConnectionRequest) {
		b.Services = []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}}
	})
	requireStatus(t, http.StatusBadRequest, err)
	// The app names no authorize URL, which the authorization code grant
	// needs.
	_, err = create(admin, "work", func(b *apigen.CreateConnectionRequest) { b.Grant = nil })
	requireStatus(t, http.StatusBadRequest, err)

	conn, err := create(admin, "work", nil)
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusConnected, conn.Status)
	assert.Equal(t, apigen.ConnectionGrantClientCredentials, conn.Grant)
	assert.False(t, conn.RefreshTokenConfigured)
	fetched, err := f.api.FetchConnectionToken(admin, apigen.FetchConnectionTokenRequestObject{Name: "work", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.FetchConnectionToken200JSONResponse](fetched, err))
	assert.Equal(t, int64(2), f.storedState(t, "work").Generation)

	refused := f.createOAuth2App(t, &apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL())}, "wrong-secret")
	pending, err := create(admin, "refused", func(b *apigen.CreateConnectionRequest) { b.App = refused.Id })
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusPending, pending.Status)
	assert.Contains(t, valueOf(pending.StatusReason), "invalid_client")
	again, err := f.api.FetchConnectionToken(admin, apigen.FetchConnectionTokenRequestObject{Name: "refused", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadGateway, expectResponse[apigen.FetchConnectionToken200JSONResponse](again, err))

	for _, resp := range []any{app, conn, fetched, pending, f.audit.entries} {
		payload := mustJSON(t, resp)
		for _, secret := range []string{testClientSecret, "wrong-secret", "at-1", "at-2"} {
			assert.NotContains(t, payload, secret)
		}
	}
}

func (f *connectionsFixture) createOAuth2App(t *testing.T, e *apigen.OAuthAppEndpoints, secret string) apigen.OAuthApp {
	t.Helper()
	body := oauth2AppRequest(e)
	body.ClientSecret = &secret
	resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
	require.NoError(t, expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err))
	return apigen.OAuthApp(resp.(apigen.CreateOAuthApp201JSONResponse))
}

func (f *connectionsFixture) storedState(t *testing.T, name string) *connection.TokenState {
	t.Helper()
	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: name})
	require.NoError(t, err)
	st, err := f.store.TokenState(t.Context(), conn)
	require.NoError(t, err)
	return st
}

func oauth2AppRequest(e *apigen.OAuthAppEndpoints) *apigen.CreateOAuthAppRequest {
	return &apigen.CreateOAuthAppRequest{
		Name:         "Example",
		Provider:     apigen.CreateOAuthAppRequestProviderOauth2,
		ClientId:     new("client-id"),
		ClientSecret: new(testClientSecret),
		ClientType:   new(apigen.OAuthClientTypeWeb),
		Endpoints:    e,
	}
}

// endpoints returns the authorize and token URLs under base.
func endpoints(base string) *apigen.OAuthAppEndpoints {
	return &apigen.OAuthAppEndpoints{AuthorizeUrl: new(base + "/authorize"), TokenUrl: new(base + "/token")}
}
