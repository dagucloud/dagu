// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

const (
	testCode      = "authorization-code-value"
	testPublicURL = "https://dagu.example.com"
)

// A paste connect runs over the API: start, the pasted redirect, the
// account to confirm, and a confirm that only the starter may send. A
// reconnect leaves the live tokens until it is confirmed, so its cancel
// keeps them. No response or audit entry holds a token, code, or secret.
func TestConnectFlow(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createDesktopApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)
	starter, other := managerIn("ops", "starter"), managerIn("ops", "other")

	start := f.startAuthorization(t, starter, nil)
	assert.Equal(t, apigen.ConnectionRedirectModePaste, start.Mode)
	assert.Equal(t, "http://127.0.0.1:1/oauth/callback", start.RedirectUri)
	assert.Equal(t, "desktop-client-id", start.ClientId)
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseWaiting, f.session(t, viewerIn("ops"), start.Session).Phase)

	authURL, err := url.Parse(start.AuthorizationUrl)
	require.NoError(t, err)
	state := authURL.Query().Get("state")
	pasted := start.RedirectUri + "?" + url.Values{"code": {testCode}, "state": {state}}.Encode()
	complete, err := f.api.CompleteConnectionAuthorization(starter, apigen.CompleteConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.CompleteConnectionAuthorizationParams{Workspace: new("ops")},
		Body:   &apigen.CompleteConnectionAuthorizationRequest{RedirectUrl: &pasted},
	})
	require.NoError(t, expectResponse[apigen.CompleteConnectionAuthorization204Response](complete, err))

	pending := f.session(t, starter, start.Session)
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseConfirm, pending.Phase)
	assert.Equal(t, testAccount, valueOf(pending.Account))
	assert.Equal(t, []apigen.ConnectionProbe{{Service: "gmail", Ok: true}}, valueOf(pending.Probes))

	confirm := func(ctx context.Context) (apigen.ConfirmConnectionAuthorizationResponseObject, error) {
		return f.api.ConfirmConnectionAuthorization(ctx, apigen.ConfirmConnectionAuthorizationRequestObject{
			Name:   "work",
			Params: apigen.ConfirmConnectionAuthorizationParams{Workspace: new("ops")},
			Body:   &apigen.ConfirmConnectionAuthorizationRequest{Session: start.Session},
		})
	}
	_, err = confirm(other)
	requireForbidden(t, err, "only the starter confirms")
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseConfirm, f.session(t, starter, start.Session).Phase)
	confirmed, err := confirm(starter)
	require.NoError(t, err)
	conn := confirmed.(apigen.ConfirmConnectionAuthorization200JSONResponse)
	assert.Equal(t, apigen.ConnectionStatusConnected, conn.Status)
	assert.Equal(t, testAccount, valueOf(conn.Account))
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseConnected, f.session(t, starter, start.Session).Phase)

	again := f.startAuthorization(t, starter, nil)
	cancel, err := f.api.CancelConnectionAuthorization(starter, apigen.CancelConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.CancelConnectionAuthorizationParams{Workspace: new("ops"), Session: again.Session},
	})
	require.NoError(t, expectResponse[apigen.CancelConnectionAuthorization204Response](cancel, err))
	cancelled := f.session(t, starter, again.Session)
	assert.Equal(t, apigen.ConnectionAuthorizationPhaseFailed, cancelled.Phase)
	assert.Equal(t, "cancelled", valueOf(cancelled.Reason))
	live, err := f.api.GetConnection(starter, apigen.GetConnectionRequestObject{Name: "work", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusConnected, live.(apigen.GetConnection200JSONResponse).Status)

	assert.Equal(t, []string{
		"oauth_app_create", "connection_create", "connection_connect", "connection_connect_confirm",
		"connection_reconnect", "connection_connect_cancel",
	}, auditActions(f.audit))
	for _, resp := range []any{start, pending, confirmed, again, cancelled, live, f.audit.entries} {
		payload := mustJSON(t, resp)
		for _, secret := range []string{testClientSecret, testRefreshToken, testAccessToken, testCode} {
			assert.NotContains(t, payload, secret)
		}
	}
	assert.NotContains(t, mustJSON(t, f.audit.entries), state)
}

// A paste connect whose expected account the provider vouches for goes
// live inside the complete, which audits the confirm with the account.
func TestCompleteConfirmsExpectedAccount(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createDesktopApp(t, admin).Id)
	start := f.startAuthorization(t, admin, &apigen.StartConnectionAuthorizationRequest{ExpectedAccount: new(testAccount)})
	authURL, err := url.Parse(start.AuthorizationUrl)
	require.NoError(t, err)
	state := authURL.Query().Get("state")

	resp, err := f.api.CompleteConnectionAuthorization(admin, apigen.CompleteConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.CompleteConnectionAuthorizationParams{Workspace: new("ops")},
		Body:   &apigen.CompleteConnectionAuthorizationRequest{State: &state, Code: new(testCode)},
	})
	require.NoError(t, expectResponse[apigen.CompleteConnectionAuthorization204Response](resp, err))

	assert.Equal(t, apigen.ConnectionAuthorizationPhaseConnected, f.session(t, admin, start.Session).Phase)
	last := f.audit.entries[len(f.audit.entries)-1]
	assert.Equal(t, "connection_connect_confirm", last.Action)
	assert.Contains(t, mustJSON(t, last), testAccount)
}

// A reconnect of a connected connection keeps its status and records no
// connection event, but its new tokens replace the refresh token expiry,
// so they read the connections again and wake the attention topic: an
// expiry that the old tokens had stops counting at once.
func TestReconnectRefreshesAttention(t *testing.T) {
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createDesktopApp(t, admin).Id)
	f.connect(t, "ops", "work")
	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.RefreshTokenExpiresAt = time.Now().Add(time.Hour)
		return nil
	})
	require.NoError(t, err)
	attention := func() apigen.ConnectionAttention {
		resp, err := f.api.GetConnectionAttention(admin, apigen.GetConnectionAttentionRequestObject{})
		require.NoError(t, err)
		return apigen.ConnectionAttention(resp.(apigen.GetConnectionAttention200JSONResponse))
	}
	require.Equal(t, 1, attention().RefreshTokenExpiring)

	start := f.startAuthorization(t, admin, &apigen.StartConnectionAuthorizationRequest{ExpectedAccount: new(testAccount)})
	authURL, err := url.Parse(start.AuthorizationUrl)
	require.NoError(t, err)
	state := authURL.Query().Get("state")
	resp, err := f.api.CompleteConnectionAuthorization(admin, apigen.CompleteConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.CompleteConnectionAuthorizationParams{Workspace: new("ops")},
		Body:   &apigen.CompleteConnectionAuthorizationRequest{State: &state, Code: new(testCode)},
	})
	require.NoError(t, expectResponse[apigen.CompleteConnectionAuthorization204Response](resp, err))

	assert.Equal(t, int32(1), f.changes.Load())
	signedIn := []apigen.ConnectionWorkspaceCount{{Workspace: "ops", Count: 1}}
	assert.Equal(t, apigen.ConnectionAttention{Workspaces: []string{}, SignedIn: &signedIn}, attention())
}

// A first sign-in records no connection event, so tokens that go live
// through a confirm, or a complete that confirms at once, read the
// connections again and wake the attention topic, and the signed-in count
// shows the connection at once.
func TestSignInWakesAttention(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected *string
	}{
		{name: "Confirm"},
		{name: "Complete", expected: new(testAccount)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConnectionsFixture(t)
			admin := f.admin()
			f.createConnection(t, admin, "ops", "work", f.createDesktopApp(t, admin).Id)
			signedIn := func() []apigen.ConnectionWorkspaceCount {
				resp, err := f.api.GetConnectionAttention(admin, apigen.GetConnectionAttentionRequestObject{})
				require.NoError(t, err)
				return valueOf(resp.(apigen.GetConnectionAttention200JSONResponse).SignedIn)
			}
			require.Empty(t, signedIn())

			start := f.startAuthorization(t, admin, &apigen.StartConnectionAuthorizationRequest{ExpectedAccount: tc.expected})
			authURL, err := url.Parse(start.AuthorizationUrl)
			require.NoError(t, err)
			state := authURL.Query().Get("state")
			resp, err := f.api.CompleteConnectionAuthorization(admin, apigen.CompleteConnectionAuthorizationRequestObject{
				Name:   "work",
				Params: apigen.CompleteConnectionAuthorizationParams{Workspace: new("ops")},
				Body:   &apigen.CompleteConnectionAuthorizationRequest{State: &state, Code: new(testCode)},
			})
			require.NoError(t, expectResponse[apigen.CompleteConnectionAuthorization204Response](resp, err))
			if tc.expected == nil {
				assert.Zero(t, f.changes.Load(), "a session waiting to be confirmed holds no live tokens")
				_, err = f.api.ConfirmConnectionAuthorization(admin, apigen.ConfirmConnectionAuthorizationRequestObject{
					Name:   "work",
					Params: apigen.ConfirmConnectionAuthorizationParams{Workspace: new("ops")},
					Body:   &apigen.ConfirmConnectionAuthorizationRequest{Session: start.Session},
				})
				require.NoError(t, err)
			}

			assert.Equal(t, int32(1), f.changes.Load())
			assert.Equal(t, []apigen.ConnectionWorkspaceCount{{Workspace: "ops", Count: 1}}, signedIn())
		})
	}
}

// Only a manager starts, completes, confirms, or cancels a connect. A
// developer, who may test the connection, may do none of them.
func TestConnectRoles(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createDesktopApp(t, admin).Id)
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	ws := new("ops")
	for name, call := range map[string]func() error{
		"Start": func() error {
			_, err := f.api.StartConnectionAuthorization(developer, apigen.StartConnectionAuthorizationRequestObject{
				Name: "work", Params: apigen.StartConnectionAuthorizationParams{Workspace: ws},
			})
			return err
		},
		"Complete": func() error {
			_, err := f.api.CompleteConnectionAuthorization(developer, apigen.CompleteConnectionAuthorizationRequestObject{
				Name: "work", Params: apigen.CompleteConnectionAuthorizationParams{Workspace: ws},
				Body: &apigen.CompleteConnectionAuthorizationRequest{State: new("state"), Code: new(testCode)},
			})
			return err
		},
		"Confirm": func() error {
			_, err := f.api.ConfirmConnectionAuthorization(developer, apigen.ConfirmConnectionAuthorizationRequestObject{
				Name: "work", Params: apigen.ConfirmConnectionAuthorizationParams{Workspace: ws},
				Body: &apigen.ConfirmConnectionAuthorizationRequest{Session: "session"},
			})
			return err
		},
		"Cancel": func() error {
			_, err := f.api.CancelConnectionAuthorization(developer, apigen.CancelConnectionAuthorizationRequestObject{
				Name: "work", Params: apigen.CancelConnectionAuthorizationParams{Workspace: ws, Session: "session"},
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			requireForbidden(t, call())
		})
	}
}

// On a server without a public URL, a client file uploaded from the
// server's localhost origin must list the callback at that origin, since a
// session started there redirects to it.
func TestClientFileLocalhost(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	ctx := apiv1.WithLocalhostOrigin(f.admin(), "http://localhost:8080")
	create := func(redirect string) error {
		file := `{"web": {"client_id": "client-1.apps.googleusercontent.com", "client_secret": "` + testClientSecret + `", "redirect_uris": ["` + redirect + `"]}}`
		resp, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{Body: &apigen.CreateOAuthAppRequest{
			Name: "Google", Provider: apigen.CreateOAuthAppRequestProviderGoogle, ClientFile: &file,
		}})
		return expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err)
	}
	err := create(testPublicURL + "/oauth/callback")
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "http://localhost:8080/oauth/callback")
	require.NoError(t, create("http://localhost:8080/oauth/callback"))
}

// A web app registered from a request at localhost, on a server without a
// public URL, records the callback at that origin. A session started at
// localhost from any origin then redirects there, and one started
// elsewhere has no server callback. A request over HTTPS, or a server
// with a public URL, records none.
func TestLocalhostCallback(t *testing.T) {
	t.Parallel()
	const callback = "http://localhost:8080/oauth/callback"
	f := newConnectionsFixture(t)
	app := f.createApp(t, apiv1.WithLocalhostOrigin(f.admin(), "http://localhost:8080"))
	require.NotNil(t, app.CallbackUri)
	assert.Equal(t, callback, *app.CallbackUri)
	f.createConnection(t, f.admin(), "ops", "work", app.Id)
	start := func(ctx context.Context) (apigen.StartConnectionAuthorizationResponseObject, error) {
		return f.api.StartConnectionAuthorization(ctx, apigen.StartConnectionAuthorizationRequestObject{
			Name: "work", Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
		})
	}
	resp, err := start(apiv1.WithLocalhostOrigin(f.admin(), "http://127.0.0.1:9090"))
	require.NoError(t, err)
	started := resp.(apigen.StartConnectionAuthorization200JSONResponse)
	assert.Equal(t, apigen.ConnectionRedirectModeServerCallback, started.Mode)
	assert.Equal(t, callback, started.RedirectUri)
	_, err = start(f.admin())
	requireStatus(t, http.StatusBadRequest, err)

	assert.Nil(t, f.createApp(t, apiv1.WithLocalhostOrigin(f.admin(), "https://localhost:8443")).CallbackUri)
	public := newConnectionsFixture(t, apiv1.WithPublicURLResolver(func() string { return testPublicURL }))
	assert.Nil(t, public.createApp(t, apiv1.WithLocalhostOrigin(public.admin(), "http://localhost:8080")).CallbackUri)
}

// The redirect mode follows the app's client type and the server's public
// URL. A mode that does not work starts no session.
func TestStartConnectionRedirect(t *testing.T) {
	t.Parallel()
	start := func(f *connectionsFixture, mode *apigen.ConnectionRedirectMode) (apigen.StartConnectionAuthorizationResponseObject, error) {
		return f.api.StartConnectionAuthorization(f.admin(), apigen.StartConnectionAuthorizationRequestObject{
			Name:   "work",
			Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
			Body:   &apigen.StartConnectionAuthorizationRequest{Mode: mode},
		})
	}
	private := newConnectionsFixture(t)
	private.createConnection(t, private.admin(), "ops", "work", private.createApp(t, private.admin()).Id)
	// A web client needs a public URL.
	_, err := start(private, nil)
	requireStatus(t, http.StatusBadRequest, err)

	public := newConnectionsFixture(t, apiv1.WithPublicURLResolver(func() string { return testPublicURL }))
	public.createConnection(t, public.admin(), "ops", "work", public.createApp(t, public.admin()).Id)
	resp, err := start(public, nil)
	require.NoError(t, err)
	started := resp.(apigen.StartConnectionAuthorization200JSONResponse)
	assert.Equal(t, apigen.ConnectionRedirectModeServerCallback, started.Mode)
	assert.Equal(t, testPublicURL+"/oauth/callback", started.RedirectUri)
	assert.Equal(t, "client-id", started.ClientId)
	// An explicit empty mode is not an omitted one.
	_, err = start(public, new(apigen.ConnectionRedirectMode("")))
	requireStatus(t, http.StatusBadRequest, err)
	// Paste needs a desktop client.
	_, err = start(public, new(apigen.ConnectionRedirectModePaste))
	requireStatus(t, http.StatusBadRequest, err)
}

// The providers list each service with its scopes and setup pages, and
// the redirect modes, with the URI to register, follow the server's public
// URL.
func TestListConnectionProviders(t *testing.T) {
	t.Parallel()
	list := func(f *connectionsFixture) apigen.ListConnectionProviders200JSONResponse {
		t.Helper()
		resp, err := f.api.ListConnectionProviders(viewerIn("ops"), apigen.ListConnectionProvidersRequestObject{})
		require.NoError(t, err)
		return resp.(apigen.ListConnectionProviders200JSONResponse)
	}
	paste := apigen.ConnectionRedirect{Mode: apigen.ConnectionRedirectModePaste, ClientType: apigen.OAuthClientTypeDesktop, RedirectUri: new("http://127.0.0.1:1/oauth/callback")}
	loopback := apigen.ConnectionRedirect{Mode: apigen.ConnectionRedirectModeLoopback, ClientType: apigen.OAuthClientTypeDesktop}

	private := list(newConnectionsFixture(t))
	assert.Nil(t, private.PublicUrl)
	assert.Equal(t, []apigen.ConnectionRedirect{loopback, paste}, private.Redirects)

	public := list(newConnectionsFixture(t, apiv1.WithPublicURLResolver(func() string { return testPublicURL })))
	assert.Equal(t, []apigen.ConnectionRedirect{
		{Mode: apigen.ConnectionRedirectModeServerCallback, ClientType: apigen.OAuthClientTypeWeb, RedirectUri: new(testPublicURL + "/oauth/callback")},
		loopback, paste,
	}, public.Redirects)

	// Every provider comes in the order people are offered them, and each
	// one the server connects is available. The mcp and oauth2 providers
	// have no presets: an mcp connection names its MCP server, and an
	// oauth2 app its endpoints and its connections their scopes.
	var names []apigen.ConnectionProviderName
	var available []bool
	for _, p := range public.Providers {
		names, available = append(names, p.Name), append(available, valueOf(p.Available))
	}
	assert.Equal(t, []apigen.ConnectionProviderName{
		apigen.ConnectionProviderNameGoogle, apigen.ConnectionProviderNameMcp, apigen.ConnectionProviderNameOauth2,
		apigen.ConnectionProviderNameModel, apigen.ConnectionProviderNameAws, apigen.ConnectionProviderNameGcp,
		apigen.ConnectionProviderNameAzure, apigen.ConnectionProviderNameVault, apigen.ConnectionProviderNameOidc,
	}, names)
	assert.NotContains(t, available, false)
	assert.Empty(t, public.Providers[1].Services)
	assert.Empty(t, public.Providers[2].Services)
	assert.Nil(t, public.Providers[0].ModelPresets)
	google := public.Providers[0]
	assert.Equal(t, apigen.ConnectionProviderNameGoogle, google.Name)
	assert.Equal(t, []string{"openid", "email"}, google.UserScopes)
	require.NotNil(t, google.SetupLinks)
	assert.NotEmpty(t, valueOf(google.SetupLinks.Clients))
	gmail := google.Services[0]
	assert.Equal(t, "gmail", gmail.Name)
	assert.Equal(t, "https://gmailmcp.googleapis.com/mcp/v1", valueOf(gmail.McpUrl))
	assert.Equal(t, []string{"https://www.googleapis.com/auth/gmail.readonly"}, gmail.ReadScopes)
	assert.Equal(t, []string{"gmail.googleapis.com", "gmailmcp.googleapis.com"}, gmail.Apis)
	assert.Contains(t, valueOf(gmail.EnableApisUrl), "gmail.googleapis.com,gmailmcp.googleapis.com")

	// The model provider lists its presets with each protocol's defaults
	// and the protocol whose base URL a read of the models uses. custom
	// comes last, with every protocol and no defaults.
	model := public.Providers[3]
	assert.Empty(t, model.Services)
	require.NotNil(t, model.ModelPresets)
	presets := *model.ModelPresets
	assert.Equal(t, apigen.ModelPreset{Name: "openai", Protocols: []apigen.ModelPresetProtocol{
		{Protocol: apigen.ModelProtocolNameOpenaiResponses, BaseUrl: new("https://api.openai.com/v1"), Auth: new(apigen.ModelAuthBearer), HasModelsUrl: true},
		{Protocol: apigen.ModelProtocolNameOpenaiChat, BaseUrl: new("https://api.openai.com/v1"), Auth: new(apigen.ModelAuthBearer)},
	}}, presets[1])
	vllm := presets[slices.IndexFunc(presets, func(p apigen.ModelPreset) bool { return p.Name == "vllm" })]
	assert.True(t, vllm.Local)
	assert.Nil(t, vllm.Protocols[0].BaseUrl, "a person gives a vllm server's base URL")
	assert.Equal(t, apigen.ModelPreset{Name: "custom", Protocols: []apigen.ModelPresetProtocol{
		{Protocol: apigen.ModelProtocolNameAnthropicMessages},
		{Protocol: apigen.ModelProtocolNameOpenaiChat},
		{Protocol: apigen.ModelProtocolNameOpenaiResponses},
		{Protocol: apigen.ModelProtocolNameGeminiGenerateContent},
	}}, presets[len(presets)-1])
}

// A test probes each service with the connection's live token, and the
// tools come from the stored catalog. A developer may do both and a viewer
// neither. A connection that never connected cannot be tested.
func TestTestConnectionAndTools(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createApp(t, admin).Id)
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	viewer := viewerIn("ops")
	test := func(ctx context.Context) (apigen.TestConnectionResponseObject, error) {
		return f.api.TestConnection(ctx, apigen.TestConnectionRequestObject{Name: "work", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	}
	tools := func(ctx context.Context, server *string) (apigen.ListConnectionToolsResponseObject, error) {
		return f.api.ListConnectionTools(ctx, apigen.ListConnectionToolsRequestObject{Name: "work", Params: apigen.ListConnectionToolsParams{Workspace: new("ops"), Server: server}})
	}

	// A pending connection has no token to test.
	_, err := test(developer)
	requireStatus(t, http.StatusConflict, err)
	f.connect(t, "ops", "work")
	tested, err := test(developer)
	require.NoError(t, err)
	assert.Equal(t, []apigen.ConnectionProbe{{Service: "gmail", Ok: true}}, tested.(apigen.TestConnection200JSONResponse).Services)
	assert.Equal(t, []string{testAccessToken}, f.provider.probed, "the probe uses the live token")
	_, err = test(viewer)
	requireForbidden(t, err)
	// A refresh that may pass later fails the test with the provider's error.
	f.tokens.err = fmt.Errorf("refresh connection %q: Google answered HTTP 503: %w", "work", broker.ErrRefreshFailed)
	_, err = test(developer)
	requireStatus(t, http.StatusBadGateway, err)
	assert.ErrorContains(t, err, "HTTP 503")
	f.tokens.err = nil

	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.NoError(t, err)
	_, err = f.store.SaveCatalog(t.Context(), conn, &connection.Catalog{
		Service:  "gmail",
		ListedAt: time.Now(),
		Tools: []connection.Tool{{
			Name: "search_threads", Description: "Search mail",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","maximum":9007199254740993}}}`),
			Annotations: json.RawMessage(`{"readOnlyHint":true}`),
		}},
	})
	require.NoError(t, err)
	listed, err := tools(developer, nil)
	require.NoError(t, err)
	servers := listed.(apigen.ListConnectionTools200JSONResponse).Servers
	require.Len(t, servers, 1)
	assert.Equal(t, "gmail", servers[0].Server)
	require.Len(t, servers[0].Tools, 1)
	tool := servers[0].Tools[0]
	assert.Equal(t, "search_threads", tool.Name)
	assert.Equal(t, "object", tool.InputSchema["type"])
	assert.Contains(t, mustJSON(t, tool), `"maximum":9007199254740993`, "a large integer keeps its literal")
	assert.Equal(t, map[string]any{"readOnlyHint": true}, valueOf(tool.Annotations))
	// calendar is not a service of the connection.
	_, err = tools(developer, new("calendar"))
	requireStatus(t, http.StatusBadRequest, err)
	_, err = tools(viewer, nil)
	requireForbidden(t, err)

	for _, resp := range []any{tested, listed} {
		payload := mustJSON(t, resp)
		for _, secret := range []string{testClientSecret, testRefreshToken, testAccessToken} {
			assert.NotContains(t, payload, secret)
		}
	}
}

// Stored tools come from the saved catalog whatever its age, so a stale
// catalog is served as saved instead of being listed again.
func TestStoredConnectionTools(t *testing.T) {
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createApp(t, admin).Id)
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})

	servers, err := f.api.StoredConnectionTools(developer, "work", new("ops"))
	require.NoError(t, err)
	require.Len(t, servers, 1)
	assert.Empty(t, servers[0].Tools)
	assert.Contains(t, valueOf(servers[0].Error), "not listed yet")

	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.NoError(t, err)
	listedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	_, err = f.store.SaveCatalog(t.Context(), conn, &connection.Catalog{
		Service: "gmail", ListedAt: listedAt,
		Tools: []connection.Tool{{Name: "search_threads", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	})
	require.NoError(t, err)
	servers, err = f.api.StoredConnectionTools(developer, "work", new("ops"))
	require.NoError(t, err)
	require.Len(t, servers, 1)
	assert.Nil(t, servers[0].Error)
	assert.True(t, listedAt.Equal(valueOf(servers[0].ListedAt)))
	require.Len(t, servers[0].Tools, 1)
	assert.Equal(t, "search_threads", servers[0].Tools[0].Name)

	_, err = f.api.StoredConnectionTools(viewerIn("ops"), "work", new("ops"))
	requireForbidden(t, err)
}

// Each starter DAG names the requested connection, and a name that breaks
// the name rule is refused.
func TestListConnectionTemplates(t *testing.T) {
	f := newConnectionsFixture(t)
	list := func(name string) (apigen.ListConnectionTemplatesResponseObject, error) {
		return f.api.ListConnectionTemplates(viewerIn("ops"), apigen.ListConnectionTemplatesRequestObject{
			Params: apigen.ListConnectionTemplatesParams{Connection: name},
		})
	}

	resp, err := list("work")
	require.NoError(t, err)
	templates := resp.(apigen.ListConnectionTemplates200JSONResponse).Templates
	require.NotEmpty(t, templates)
	for _, tmpl := range templates {
		assert.Contains(t, tmpl.Spec, `connection: "work"`, tmpl.Id)
	}

	_, err = list("Work Google")
	requireStatus(t, http.StatusBadRequest, err)
}

func (f *connectionsFixture) createDesktopApp(t *testing.T, ctx context.Context) apigen.OAuthApp {
	t.Helper()
	body := googleAppRequest()
	body.Name, body.ClientId, body.ClientType = "Google desktop", new("desktop-client-id"), new(apigen.OAuthClientTypeDesktop)
	resp, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{Body: body})
	require.NoError(t, err)
	return apigen.OAuthApp(resp.(apigen.CreateOAuthApp201JSONResponse))
}

func (f *connectionsFixture) startAuthorization(t *testing.T, ctx context.Context, body *apigen.StartConnectionAuthorizationRequest) apigen.StartConnectionAuthorization200JSONResponse {
	t.Helper()
	resp, err := f.api.StartConnectionAuthorization(ctx, apigen.StartConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
		Body:   body,
	})
	require.NoError(t, err)
	return resp.(apigen.StartConnectionAuthorization200JSONResponse)
}

func (f *connectionsFixture) session(t *testing.T, ctx context.Context, session string) apigen.GetConnectionAuthorization200JSONResponse {
	t.Helper()
	resp, err := f.api.GetConnectionAuthorization(ctx, apigen.GetConnectionAuthorizationRequestObject{
		Name:   "work",
		Params: apigen.GetConnectionAuthorizationParams{Workspace: new("ops"), Session: session},
	})
	require.NoError(t, err)
	return resp.(apigen.GetConnectionAuthorization200JSONResponse)
}

// managerIn returns a user named id who manages ws alone.
func managerIn(ws, id string) context.Context {
	return auth.WithUser(context.Background(), &auth.User{
		ID: id, Username: id, Role: auth.RoleViewer,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: ws, Role: auth.RoleManager}}},
		AuthProvider:    auth.AuthProviderCloud,
	})
}

// Try it needs developer and one of the connection's MCP services, and
// refuses arguments or answer content over 64 KiB. A call returns what an
// mcp.call step writes, here the auth error of a pending connection, and is
// audited without its arguments. An answer to a form this server does not
// hold fails with call_not_found.
func TestCallConnectionTool(t *testing.T) {
	f := newConnectionsFixture(t)
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createApp(t, admin).Id)
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	args := json.RawMessage(`{"query":"typed-by-the-person"}`)
	call := func(ctx context.Context, server string) (apigen.CallConnectionToolResponseObject, error) {
		return f.api.CallConnectionTool(ctx, apigen.CallConnectionToolRequestObject{
			Name: "work", Tool: "search_threads",
			Params: apigen.CallConnectionToolParams{Workspace: new("ops")},
			Body:   &apigen.ConnectionToolCallRequest{Server: &server, Arguments: &args},
		})
	}
	answer := func(content json.RawMessage) error {
		_, err := f.api.AnswerConnectionToolCall(developer, apigen.AnswerConnectionToolCallRequestObject{
			Name: "work", Call: "unknown",
			Params: apigen.AnswerConnectionToolCallParams{Workspace: new("ops")},
			Body:   &apigen.ConnectionToolCallAnswer{Action: apigen.ConnectionToolCallAnswerActionAccept, Content: &content},
		})
		return err
	}
	oversized := json.RawMessage(`{"text":"` + strings.Repeat("x", 64<<10) + `"}`)

	_, err := call(viewerIn("ops"), "gmail")
	requireForbidden(t, err)
	_, err = call(developer, "calendar")
	requireStatus(t, http.StatusBadRequest, err)
	_, err = f.api.CallConnectionTool(developer, apigen.CallConnectionToolRequestObject{
		Name: "work", Tool: "search_threads",
		Params: apigen.CallConnectionToolParams{Workspace: new("ops")},
		Body:   &apigen.ConnectionToolCallRequest{Server: new("gmail"), Arguments: &oversized},
	})
	requireStatus(t, http.StatusRequestEntityTooLarge, err)
	requireStatus(t, http.StatusRequestEntityTooLarge, answer(oversized))

	resp, err := call(developer, "gmail")
	require.NoError(t, err)
	done := resp.(apigen.CallConnectionTool200JSONResponse)
	assert.Equal(t, apigen.ConnectionToolCallResponseStatusDone, done.Status)
	var output struct {
		Error map[string]any `json:"error"`
	}
	require.NoError(t, json.Unmarshal(valueOf(done.Output), &output))
	assert.Equal(t, "auth", output.Error["kind"])
	assert.Equal(t, "reconnect_required", output.Error["detail"])

	var apiErr *apiv1.Error
	require.ErrorAs(t, answer(json.RawMessage(`{}`)), &apiErr)
	assert.Equal(t, apigen.ErrorCodeCallNotFound, apiErr.Code)

	assert.Equal(t, "connection_tool_call", auditActions(f.audit)[len(f.audit.entries)-1])
	assert.NotContains(t, mustJSON(t, f.audit.entries), "typed-by-the-person")
}
