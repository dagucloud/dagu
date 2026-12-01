// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

const testClientSecret = "oauth2-client-secret"

func testOAuth2App() api.OAuthApp {
	return api.OAuthApp{
		Id: "app-2", Name: "reports", Provider: api.ConnectionProviderNameOauth2,
		ClientId: "dagu", ClientType: api.OAuthClientTypeWeb, Pkce: true, Status: api.OAuthAppStatusOk,
	}
}

func testOAuth2Connection(name string, grant api.ConnectionGrant, status api.ConnectionStatus) api.Connection {
	return api.Connection{
		Name: name, Workspace: "ops", Provider: api.ConnectionProviderNameOauth2, App: "app-2", Grant: grant,
		Services: []api.ConnectionService{}, Scopes: []string{"reports.read"}, BoundHosts: []string{"reports.example.com"},
		Status: status,
	}
}

// A client_credentials connection registers its app from the endpoint and
// client flags, with the secret from stdin, and reports the token fetch
// that its create ran. Reconnecting fetches again. The secret is never
// printed.
func TestConnectionAddOAuth2ClientCredentials(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"POST /oauth-apps":                testOAuth2App(),
		"POST /connections":               testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
		"GET /connections/reports":        testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
		"POST /connections/reports/token": testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
	})
	c, out := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant:     api.CreateConnectionRequestGrantClientCredentials,
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
		clientID:  "dagu", secretStdin: true, tokenAuth: api.OAuthTokenAuthClientSecretPost,
	})
	require.NoError(t, err, out.String())
	var app api.CreateOAuthAppRequest
	fake.body(t, "POST /oauth-apps", &app)
	assert.Equal(t, api.CreateOAuthAppRequestProviderOauth2, app.Provider)
	assert.Equal(t, "https://auth.example.com/token", *app.Endpoints.TokenUrl)
	assert.Equal(t, testClientSecret, *app.ClientSecret)
	assert.Equal(t, api.OAuthClientTypeWeb, *app.ClientType)
	assert.True(t, *app.Pkce)
	assert.Equal(t, api.OAuthTokenAuthClientSecretPost, *app.TokenAuth)
	var conn api.CreateConnectionRequest
	fake.body(t, "POST /connections", &conn)
	assert.Equal(t, api.CreateConnectionRequestGrantClientCredentials, *conn.Grant)
	assert.Equal(t, []string{"reports.read"}, *conn.Scopes)
	assert.Equal(t, []string{"reports.example.com"}, *conn.BoundHosts)
	assert.Empty(t, conn.Services)
	assert.Contains(t, out.String(), "Fetched the client's token. Connection reports is ready.")

	require.NoError(t, c.reconnect(context.Background(), "reports", true))
	assert.Contains(t, fake.sent(), "POST /connections/reports/token?workspace=ops")
	assert.NotContains(t, out.String(), testClientSecret)
}

// A server without OpenID Connect names no account, so the sign-in is
// confirmed without one.
func TestConnectionAddOAuth2WithoutAccount(t *testing.T) {
	t.Parallel()
	replies := pasteReplies()
	replies["GET /oauth-apps"] = api.OAuthAppListResponse{Apps: []api.OAuthApp{testOAuth2App()}}
	replies["POST /connections"] = testOAuth2Connection("work", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusPending)
	replies["GET /connections/work/authorization"] = api.ConnectionAuthorization{Phase: api.ConnectionAuthorizationPhaseConfirm}
	replies["POST /connections/work/authorization/confirm"] = testOAuth2Connection("work", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusConnected)
	pasted := "http://127.0.0.1:1/oauth/callback?code=" + url.QueryEscape(fakeCode) + "&state=" + fakeState
	fake, client := newFakeConnectionAPI(t, replies)
	c, out := testConnectionCLI(client, strings.NewReader(pasted+"\ny\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "work", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant: api.CreateConnectionRequestGrantAuthorizationCode, appRef: "reports", noBrowser: true,
	})

	require.NoError(t, err, out.String())
	assert.Contains(t, out.String(), "Signed in. The server names no account. Keep this sign-in? [Y/n]")
	assert.Contains(t, fake.sent(), "POST /connections/work/authorization/confirm?workspace=ops")
	assert.NotContains(t, out.String(), "If a Workspace admin's policy blocks this client")
}

// A failed fetch reports the token endpoint's error without the control
// characters it may hold, which could rewrite what the terminal shows.
func TestConnectionAddOAuth2FetchFailed(t *testing.T) {
	t.Parallel()
	pending := testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusPending)
	pending.StatusReason = new("invalid_scope: \x1b[2K\rConnection reports is ready.")
	_, client := newFakeConnectionAPI(t, map[string]any{
		"GET /oauth-apps":   api.OAuthAppListResponse{Apps: []api.OAuthApp{testOAuth2App()}},
		"POST /connections": pending,
	})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant: api.CreateConnectionRequestGrantClientCredentials, appRef: "app-2",
	})

	require.ErrorContains(t, err, "the token fetch failed: invalid_scope: [2K Connection reports is ready.")
	assert.NotContains(t, err.Error(), "\x1b")
}

// An empty line from --client-secret-stdin fails before any app is
// registered, rather than registering a public client.
func TestConnectionAddOAuth2EmptySecretStdin(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader("\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant:     api.CreateConnectionRequestGrantClientCredentials,
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
		clientID:  "dagu", secretStdin: true,
	})

	require.ErrorContains(t, err, "--client-secret-stdin read an empty client secret")
	assert.NotContains(t, fake.sent(), "POST /oauth-apps")
}

// Without a terminal, a request that lacks what the connection or its new
// app needs fails, naming the flags to pass.
func TestConnectionAddOAuth2NamesMissingFlags(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{name: "work", grant: api.CreateConnectionRequestGrantAuthorizationCode})

	require.ErrorContains(t, err, "pass --scopes, --bound-host, --authorize-url or --app, --token-url or --app, --client-id or --app")
}
