// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"cmp"
	"context"
	"net/http"
	"testing"
	"time"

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
		tokenAuth  *apigen.OAuthTokenAuth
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
		{name: "FormAuth", endpoints: endpoints("https://auth.example.com"), tokenAuth: new(apigen.OAuthTokenAuthClientSecretPost)},
		{name: "TokenAuthForGoogle", provider: apigen.CreateOAuthAppRequestProviderGoogle, tokenAuth: new(apigen.OAuthTokenAuthClientSecretPost), wantStatus: http.StatusBadRequest},
		{name: "SecretInQuery", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?client_secret=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		{name: "TokenInQuery", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?token=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		{name: "CamelCaseSecret", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?clientSecret=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		{name: "SecretSuffix", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?subscription-key=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		{name: "AzureSig", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?sig=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		// u.Query would drop these pairs, and with them the credential.
		{name: "MalformedEscape", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?client_secret=" + testClientSecret + "%zz")}, wantStatus: http.StatusBadRequest},
		{name: "Semicolon", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?x=1;client_secret=" + testClientSecret)}, wantStatus: http.StatusBadRequest},
		{name: "PlainQuery", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token?tenant=acme&api-version=2&token_type_hint=x")}},
		{name: "UserInfo", endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("https://dagu:" + testClientSecret + "@auth.example.com/token")}, wantStatus: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := oauth2AppRequest(tt.endpoints)
			body.Pkce, body.TokenAuth = tt.pkce, tt.tokenAuth
			if tt.provider != "" {
				body.Provider, body.Endpoints = tt.provider, nil
			}
			resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
			err = expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err)
			if tt.wantStatus != 0 {
				requireStatus(t, tt.wantStatus, err)
				assert.NotContains(t, err.Error(), testClientSecret)
				return
			}
			require.NoError(t, err)
			app := resp.(apigen.CreateOAuthApp201JSONResponse)
			assert.Equal(t, tt.endpoints, app.Endpoints)
			assert.Equal(t, tt.pkce == nil, app.Pkce)
			assert.Equal(t, cmp.Or(valueOf(tt.tokenAuth), apigen.OAuthTokenAuthClientSecretBasic), valueOf(app.TokenAuth))
		})
	}
}

// A change of an oauth2 app's endpoints replaces only the URLs it gives,
// as the change of any other field does, and an empty URL clears one.
func TestUpdateOAuth2AppEndpoints(t *testing.T) {
	f := newConnectionsFixture(t)
	created := f.createOAuth2App(t, &apigen.OAuthAppEndpoints{
		AuthorizeUrl: new("https://auth.example.com/authorize"),
		TokenUrl:     new("https://auth.example.com/token"),
		RevokeUrl:    new("https://auth.example.com/revoke"),
	}, testClientSecret)

	resp, err := f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: created.Id,
		Body: &apigen.UpdateOAuthAppRequest{Endpoints: &apigen.OAuthAppEndpoints{
			TokenUrl: new("https://auth.example.com/v2/token"), RevokeUrl: new(""),
		}},
	})
	require.NoError(t, expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp, err))
	assert.Equal(t, &apigen.OAuthAppEndpoints{
		AuthorizeUrl: new("https://auth.example.com/authorize"),
		TokenUrl:     new("https://auth.example.com/v2/token"),
	}, resp.(apigen.UpdateOAuthApp200JSONResponse).Endpoints)

	resp, err = f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: created.Id,
		Body:  &apigen.UpdateOAuthAppRequest{Endpoints: &apigen.OAuthAppEndpoints{TokenUrl: new("")}},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp, err))
}

// An oauth2 app keeps the authorization parameters it is given, refuses a
// reserved one by name, and a change with an empty object clears them.
func TestOAuth2AppAuthorizationParams(t *testing.T) {
	f := newConnectionsFixture(t)
	body := oauth2AppRequest(endpoints("https://auth.example.com"))
	body.AuthorizationParams = &apigen.OAuthAuthorizationParams{"access_type": "offline"}
	resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
	require.NoError(t, expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err))
	created := resp.(apigen.CreateOAuthApp201JSONResponse)
	assert.Equal(t, &apigen.OAuthAuthorizationParams{"access_type": "offline"}, created.AuthorizationParams)

	resp2, err := f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: created.Id,
		Body:  &apigen.UpdateOAuthAppRequest{AuthorizationParams: &apigen.OAuthAuthorizationParams{"redirect_uri": "https://evil.example"}},
	})
	err = expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp2, err)
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, `"redirect_uri"`)

	resp2, err = f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: created.Id,
		Body:  &apigen.UpdateOAuthAppRequest{AuthorizationParams: &apigen.OAuthAuthorizationParams{}},
	})
	require.NoError(t, expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp2, err))
	assert.Nil(t, resp2.(apigen.UpdateOAuthApp200JSONResponse).AuthorizationParams)
}

// An authorize URL whose query names a parameter that the sign-in request
// sets itself is refused when it is set, as on create or a change of the
// URL. Other names, such as ADFS's resource, are kept. A stored app whose
// URL already has such a name still takes other changes, such as a new
// secret.
func TestOAuth2AppAuthorizeQuery(t *testing.T) {
	f := newConnectionsFixture(t)
	create := func(authorize string) (apigen.CreateOAuthAppResponseObject, error) {
		return f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: oauth2AppRequest(&apigen.OAuthAppEndpoints{
			AuthorizeUrl: new(authorize), TokenUrl: new("https://auth.example.com/token"),
		})})
	}

	resp, err := create("https://auth.example.com/authorize?resource=urn:app")
	require.NoError(t, expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err))

	resp, err = create("https://auth.example.com/authorize?client_id=other")
	err = expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err)
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, `its query names "client_id"`)

	stored, err := f.store.CreateApp(t.Context(), &connection.App{
		Name: "Legacy", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: "client-id", ClientSecret: testClientSecret, ClientType: connection.ClientTypeWeb, Status: connection.AppStatusOK,
		Endpoints: &connection.Endpoints{Authorize: "https://auth.example.com/authorize?state=x", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	update, err := f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: stored.ID, Body: &apigen.UpdateOAuthAppRequest{ClientSecret: new("rotated-secret")},
	})
	require.NoError(t, expectResponse[apigen.UpdateOAuthApp200JSONResponse](update, err))

	update, err = f.api.UpdateOAuthApp(f.admin(), apigen.UpdateOAuthAppRequestObject{
		AppId: stored.ID, Body: &apigen.UpdateOAuthAppRequest{Endpoints: &apigen.OAuthAppEndpoints{
			AuthorizeUrl: new("https://auth.example.com/v2/authorize?scope=openid"),
		}},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.UpdateOAuthApp200JSONResponse](update, err))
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
			Name: name, App: &app.Id, Grant: new(apigen.CreateConnectionRequestGrantClientCredentials),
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

	// New scopes fetch a token for them at once, since the stored one was
	// granted for the old scopes.
	patched, err := f.api.UpdateConnection(admin, apigen.UpdateConnectionRequestObject{
		Name: "work", Params: apigen.UpdateConnectionParams{Workspace: new("ops")},
		Body: &apigen.UpdateConnectionRequest{Scopes: &[]string{"read", "write"}},
	})
	require.NoError(t, expectResponse[apigen.UpdateConnection200JSONResponse](patched, err))
	// The discard of the old token and the new fetch each increase it.
	assert.Equal(t, int64(4), f.storedState(t, "work").Generation)
	requests := server.Requests()
	assert.Equal(t, "read write", requests[len(requests)-1].Scope)

	// The token acts as the app, so only an admin points it elsewhere.
	for _, body := range []*apigen.UpdateConnectionRequest{
		{Scopes: &[]string{"read"}},
		{BoundHosts: &[]string{"evil.example.com"}},
	} {
		resp, err := f.api.UpdateConnection(manager, apigen.UpdateConnectionRequestObject{
			Name: "work", Params: apigen.UpdateConnectionParams{Workspace: new("ops")}, Body: body,
		})
		requireStatus(t, http.StatusForbidden, expectResponse[apigen.UpdateConnection200JSONResponse](resp, err))
	}
	stored, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.NoError(t, err)
	assert.Equal(t, []string{"read", "write"}, stored.Scopes)
	assert.Equal(t, []string{"api.example.com"}, stored.BoundHosts)
	assert.Equal(t, int64(4), f.storedState(t, "work").Generation)

	// A scope outside RFC 6749's characters, such as one with a zero-width
	// space pasted after it, is refused.
	_, err = create(admin, "pasted", func(b *apigen.CreateConnectionRequest) { b.Scopes = &[]string{"read\u200b"} })
	requireStatus(t, http.StatusBadRequest, err)

	refused := f.createOAuth2App(t, &apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL())}, "wrong-secret")
	pending, err := create(admin, "refused", func(b *apigen.CreateConnectionRequest) { b.App = &refused.Id })
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusPending, pending.Status)
	assert.Contains(t, valueOf(pending.StatusReason), "invalid_client")
	again, err := f.api.FetchConnectionToken(admin, apigen.FetchConnectionTokenRequestObject{Name: "refused", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadGateway, expectResponse[apigen.FetchConnectionToken200JSONResponse](again, err))

	// A connection of another grant reconnects through /authorization, and
	// its refused fetch writes no audit entry.
	signIn := f.createOAuth2App(t, endpoints(server.URL), testClientSecret)
	_, err = create(admin, "user", func(b *apigen.CreateConnectionRequest) { b.App, b.Grant = &signIn.Id, nil })
	require.NoError(t, err)
	fetches := len(auditActionsOf(f.audit, "connection_token_fetch"))
	wrong, err := f.api.FetchConnectionToken(admin, apigen.FetchConnectionTokenRequestObject{Name: "user", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.FetchConnectionToken200JSONResponse](wrong, err))
	assert.Len(t, auditActionsOf(f.audit, "connection_token_fetch"), fetches)

	for _, resp := range []any{app, conn, fetched, pending, f.audit.entries} {
		payload := mustJSON(t, resp)
		for _, secret := range []string{testClientSecret, "wrong-secret", "at-1", "at-2"} {
			assert.NotContains(t, payload, secret)
		}
	}
}

// A client_credentials token fetch, at create or on request, signs the
// connection in without a connection event, so it wakes the attention
// topic, whose next read counts the connection at once. A refused fetch
// leaves the connection pending and wakes nothing.
func TestOAuth2ClientCredentialsWakeAttention(t *testing.T) {
	server := oauth2test.New(t, oauth2test.Options{ClientID: "client-id", ClientSecret: testClientSecret})
	for _, tc := range []struct {
		name string
		// secret is the app's client secret when the connection is created.
		secret string
	}{
		{name: "Create", secret: testClientSecret},
		{name: "Fetch", secret: "wrong-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConnectionsFixture(t)
			admin := f.admin()
			app := f.createOAuth2App(t, &apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL())}, tc.secret)
			// signedIn reads the attention as a refresh of the topic does.
			signedIn := func() []apigen.ConnectionWorkspaceCount {
				data, err := f.api.GetConnectionAttentionData(admin, "all")
				require.NoError(t, err)
				return valueOf(data.(apigen.ConnectionAttention).SignedIn)
			}
			require.Empty(t, signedIn())

			created, err := f.api.CreateConnection(admin, apigen.CreateConnectionRequestObject{
				Params: apigen.CreateConnectionParams{Workspace: new("ops")},
				Body: &apigen.CreateConnectionRequest{
					Name: "work", App: &app.Id, Grant: new(apigen.CreateConnectionRequestGrantClientCredentials),
					Services: []apigen.ConnectionServiceRequest{}, Scopes: &[]string{"read"}, BoundHosts: &[]string{"api.example.com"},
				},
			})
			require.NoError(t, expectResponse[apigen.CreateConnection201JSONResponse](created, err))
			if tc.secret != testClientSecret {
				assert.Zero(t, f.changes.Load(), "a refused fetch leaves the connection pending")
				updated, err := f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{
					AppId: app.Id, Body: &apigen.UpdateOAuthAppRequest{ClientSecret: new(testClientSecret)},
				})
				require.NoError(t, expectResponse[apigen.UpdateOAuthApp200JSONResponse](updated, err))
				fetched, err := f.api.FetchConnectionToken(admin, apigen.FetchConnectionTokenRequestObject{
					Name: "work", Params: apigen.FetchConnectionTokenParams{Workspace: new("ops")},
				})
				require.NoError(t, expectResponse[apigen.FetchConnectionToken200JSONResponse](fetched, err))
			}

			assert.Equal(t, int32(1), f.changes.Load())
			assert.Equal(t, []apigen.ConnectionWorkspaceCount{{Workspace: "ops", Count: 1}}, signedIn())
		})
	}
}

// A device_code connection needs an oauth2 app with a public client and a
// device URL, and a manager adds it. Its sign-in starts only in
// device_code mode, and returns the user code and where to enter it, never
// the device code. The server's poll fails the session with the
// provider's error when the user denies.
func TestOAuth2DeviceCode(t *testing.T) {
	f := newConnectionsFixture(t)
	server := oauth2test.New(t, oauth2test.Options{ClientID: "client-id"})
	manager := managerIn("ops", "bob")
	create := func(e *apigen.OAuthAppEndpoints) error {
		body := oauth2AppRequest(e)
		body.ClientSecret, body.ClientType = nil, new(apigen.OAuthClientTypePublic)
		created, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
		require.NoError(t, expectResponse[apigen.CreateOAuthApp201JSONResponse](created, err))
		app := created.(apigen.CreateOAuthApp201JSONResponse)
		resp, err := f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{
			Params: apigen.CreateConnectionParams{Workspace: new("ops")},
			Body: &apigen.CreateConnectionRequest{
				Name: "work", App: &app.Id, Grant: new(apigen.CreateConnectionRequestGrantDeviceCode),
				Services: []apigen.ConnectionServiceRequest{}, Scopes: &[]string{"read"}, BoundHosts: &[]string{"api.example.com"},
			},
		})
		return expectResponse[apigen.CreateConnection201JSONResponse](resp, err)
	}
	requireStatus(t, http.StatusBadRequest, create(&apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL())}))
	require.NoError(t, create(&apigen.OAuthAppEndpoints{TokenUrl: new(server.TokenURL()), DeviceUrl: new(server.DeviceURL())}))

	_, err := f.api.StartConnectionAuthorization(manager, apigen.StartConnectionAuthorizationRequestObject{
		Name: "work", Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
	})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "dagu connection reconnect work --workspace ops")
	started := f.startAuthorization(t, manager, &apigen.StartConnectionAuthorizationRequest{Mode: new(apigen.ConnectionRedirectModeDeviceCode)})
	assert.Equal(t, apigen.ConnectionRedirectModeDeviceCode, started.Mode)
	assert.Empty(t, started.RedirectUri)
	assert.Equal(t, server.URL+"/activate", valueOf(started.VerificationUri))
	require.NotEmpty(t, valueOf(started.UserCode))
	assert.NotContains(t, mustJSON(t, started), "dc-")

	server.AnswerDevice(t, *started.UserCode, false)
	var status apigen.GetConnectionAuthorization200JSONResponse
	require.Eventually(t, func() bool {
		status = f.session(t, manager, started.Session)
		return status.Phase != apigen.ConnectionAuthorizationPhaseWaiting
	}, 20*time.Second, 20*time.Millisecond)
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseFailed, status.Phase)
	assert.Contains(t, valueOf(status.Reason), "access_denied")
}

// A manager imports a refresh token into a connected oauth2 connection
// whose account the server's ID token names. A request that would be
// refused is refused before the token reaches the server. A token that a
// connection holds is refused with 409, and one the server refuses with
// 502, and neither stores a connection. No response or audit entry holds
// a token.
func TestOAuth2Import(t *testing.T) {
	f := newConnectionsFixture(t)
	server := oauth2test.New(t, oauth2test.Options{
		ClientID: "client-id", ClientSecret: testClientSecret, ExpiresIn: 3600,
		IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com"},
	})
	app := f.createOAuth2App(t, endpoints(server.URL), testClientSecret)
	manager := managerIn("ops", "bob")
	given := server.Grant()
	importAs := func(ctx context.Context, name, refreshToken string, change func(*apigen.ImportConnectionRequest)) (apigen.ImportConnectionResponse, error) {
		body := &apigen.ImportConnectionRequest{
			App: app.Id, Scopes: []string{"openid", "read"}, BoundHosts: []string{"api.example.com"}, RefreshToken: &refreshToken,
		}
		if change != nil {
			change(body)
		}
		resp, err := f.api.ImportConnection(ctx, apigen.ImportConnectionRequestObject{
			Name: name, Params: apigen.ImportConnectionParams{Workspace: new("ops")}, Body: body,
		})
		if err := expectResponse[apigen.ImportConnection201JSONResponse](resp, err); err != nil {
			return apigen.ImportConnectionResponse{}, err
		}
		return apigen.ImportConnectionResponse(resp.(apigen.ImportConnection201JSONResponse)), nil
	}

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	_, err := importAs(developer, "mail", given, nil)
	requireStatus(t, http.StatusForbidden, err)
	_, err = importAs(manager, "mail", given, func(b *apigen.ImportConnectionRequest) { b.BoundHosts = nil })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = importAs(manager, "mail", given, func(b *apigen.ImportConnectionRequest) {
		b.Grant = new(apigen.ImportConnectionRequestGrantDeviceCode)
	})
	requireStatus(t, http.StatusBadRequest, err)
	assert.Empty(t, server.Requests())

	imported, err := importAs(manager, "mail", given, nil)
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusConnected, imported.Connection.Status)
	assert.Equal(t, "user@example.com", valueOf(imported.Connection.Account))
	assert.True(t, imported.Connection.RefreshTokenConfigured)
	assert.Empty(t, imported.Duplicates)
	assert.Len(t, auditActionsOf(f.audit, "connection_import"), 1)

	_, err = importAs(manager, "copy", given, nil)
	requireStatus(t, http.StatusConflict, err)
	_, err = importAs(manager, "refused", "rt-unknown", nil)
	requireStatus(t, http.StatusBadGateway, err)
	for _, name := range []string{"copy", "refused"} {
		_, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: name})
		require.ErrorIs(t, err, connection.ErrNotFound, name)
	}

	payload := mustJSON(t, []any{imported, f.audit.entries})
	for _, secret := range []string{given, f.storedState(t, "mail").RefreshToken, testClientSecret} {
		assert.NotContains(t, payload, secret)
	}
}

// auditActionsOf returns the entries of store whose action is action.
func auditActionsOf(store *recordingAuditStore, action string) []string {
	var out []string
	for _, a := range auditActions(store) {
		if a == action {
			out = append(out, a)
		}
	}
	return out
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
