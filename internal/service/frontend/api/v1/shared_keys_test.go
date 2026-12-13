// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

func (f *connectionsFixture) createSharedKey(ctx context.Context, body *apigen.CreateOAuthAppRequest) (apigen.OAuthApp, error) {
	body.Provider = apigen.CreateOAuthAppRequestProviderModel
	resp, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{Body: body})
	if err := expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err); err != nil {
		return apigen.OAuthApp{}, err
	}
	return apigen.OAuthApp(resp.(apigen.CreateOAuthApp201JSONResponse)), nil
}

func (f *connectionsFixture) share(ctx context.Context, appID string, projects ...string) ([]string, error) {
	resp, err := f.api.ShareOAuthApp(ctx, apigen.ShareOAuthAppRequestObject{AppId: appID, Body: &apigen.ShareOAuthAppRequest{Projects: projects}})
	if err := expectResponse[apigen.ShareOAuthApp200JSONResponse](resp, err); err != nil {
		return nil, err
	}
	return resp.(apigen.ShareOAuthApp200JSONResponse).Projects, nil
}

func (f *connectionsFixture) getConnection(ctx context.Context, ws, name string) (apigen.Connection, error) {
	resp, err := f.api.GetConnection(ctx, apigen.GetConnectionRequestObject{Name: name, Params: apigen.GetConnectionParams{Workspace: &ws}})
	if err := expectResponse[apigen.GetConnection200JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.GetConnection200JSONResponse)), nil
}

// An admin adds a shared key and shares it with workspaces. Each gets a
// connected connection of the key's name that holds no key and shows the
// key's preset and name. A repeated share keeps those connections, and a
// workspace with another connection of the name refuses the share, named.
// No response or audit entry holds the key.
func TestShareSharedKey(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	require.NoError(t, f.workspaces.Create(t.Context(), workspace.NewWorkspace("dev", "")))

	_, err := f.createSharedKey(opsManager(), &apigen.CreateOAuthAppRequest{Name: "openai-team", Preset: new("openai"), Key: new(testModelKey)})
	requireForbidden(t, err)
	app, err := f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{Name: "openai-team", Preset: new("openai"), Key: new(testModelKey)})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameModel, app.Provider)
	assert.Nil(t, app.Kind)
	assert.Nil(t, app.ClientType)
	assert.Equal(t, "openai", valueOf(app.Preset))
	assert.True(t, valueOf(app.KeySet))
	assert.Contains(t, valueOf(app.Protocols), string(connection.ProtocolOpenAIResponses))

	_, err = f.share(opsManager(), app.Id, "ops")
	requireForbidden(t, err)
	shared, err := f.share(admin, app.Id, "ops", "global")
	require.NoError(t, err)
	assert.Equal(t, []string{"ops", "global"}, shared)
	conn, err := f.getConnection(opsManager(), "ops", "openai-team")
	require.NoError(t, err)
	assert.Equal(t, app.Id, conn.App)
	assert.Equal(t, "openai-team", valueOf(conn.SharedKey))
	assert.Equal(t, apigen.ConnectionGrantApiKey, conn.Grant)
	assert.Equal(t, apigen.ConnectionStatusConnected, conn.Status)
	assert.Equal(t, "openai", valueOf(conn.Preset))
	assert.Equal(t, valueOf(app.Protocols), valueOf(conn.Protocols))
	assert.True(t, valueOf(conn.KeySet))
	assert.Nil(t, f.storedState(t, "openai-team").ModelCredential, "the connection holds no key")

	again, err := f.share(admin, app.Id, "ops")
	require.NoError(t, err)
	assert.Empty(t, again)

	_, err = f.api.CreateConnection(admin, apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: new("dev")},
		Body:   &apigen.CreateConnectionRequest{Name: "openai-team", Provider: new(apigen.CreateConnectionRequestProviderModel), Preset: new("openai"), Key: new(testModelKey2)},
	})
	require.NoError(t, err)
	_, err = f.share(admin, app.Id, "ops", "dev")
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "dev")

	assert.Equal(t, []string{"oauth_app_create", "oauth_app_share", "oauth_app_share", "connection_create"}, auditActions(f.audit))
	for _, payload := range []string{mustJSON(t, []any{app, conn}), mustJSON(t, f.audit.entries)} {
		assert.NotContains(t, payload, testModelKey)
	}
}

// A connection request never names a shared key. A connection on one takes
// only its allowed models from its manager, and an app in use cannot be
// deleted.
func TestSharedKeyConnectionRefusals(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	manager := opsManager()
	app, err := f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{Name: "anthropic-team", Preset: new("anthropic"), Key: new(testModelKey)})
	require.NoError(t, err)

	_, err = f.createModel(manager, &apigen.CreateConnectionRequest{Name: "mine", Preset: new("anthropic"), App: &app.Id})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "shared key")
	_, err = f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: &apigen.CreateConnectionRequest{Name: "mine", App: &app.Id},
	})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "shared key")
	_, err = f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{Name: "Not A Name", Preset: new("anthropic"), Key: new(testModelKey)})
	requireStatus(t, http.StatusBadRequest, err)
	_, err = f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{Name: "with-client", Preset: new("anthropic"), Key: new(testModelKey), ClientId: new("id")})
	requireStatus(t, http.StatusBadRequest, err)

	_, err = f.share(admin, app.Id, "ops")
	require.NoError(t, err)
	updated, err := f.updateModel(manager, "anthropic-team", &apigen.UpdateConnectionRequest{AllowedModels: &[]string{"claude-sonnet-4-6"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-sonnet-4-6"}, valueOf(updated.AllowedModels))
	assert.Equal(t, "anthropic", valueOf(updated.Preset))
	for name, body := range map[string]*apigen.UpdateConnectionRequest{
		"key":       {Key: new(testModelKey2)},
		"protocols": {Protocols: &map[string]apigen.ModelProtocolRequest{"anthropic-messages": {}}},
	} {
		_, err := f.updateModel(manager, "anthropic-team", body)
		requireStatus(t, http.StatusBadRequest, err)
		assert.ErrorContains(t, err, "shared key", name)
	}

	_, err = f.api.DeleteOAuthApp(admin, apigen.DeleteOAuthAppRequestObject{AppId: app.Id})
	requireStatus(t, http.StatusConflict, err)
	_, err = f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "anthropic-team", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	_, err = f.api.DeleteOAuthApp(admin, apigen.DeleteOAuthAppRequestObject{AppId: app.Id})
	require.NoError(t, err)
}

// A connection on a shared key reads the models with the key, and Test
// does too. A 401 to the key shows on every connection on it, and a
// rotation of the key, which reaches them from the next request, ends it.
func TestSharedKeyRotation(t *testing.T) {
	t.Parallel()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer " + testModelKey:
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"llama-4"}]}`)
		case "Bearer " + testModelKey2:
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"qwen-3"}]}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(provider.Close)
	f := newConnectionsFixtureWith(t, true)
	admin := f.admin()
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	app, err := f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{
		Name: "local-team", Preset: new("vllm"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + testModelPath)}},
	})
	require.NoError(t, err)
	_, err = f.share(admin, app.Id, "ops")
	require.NoError(t, err)

	reloaded, err := f.reloadModels(developer, "local-team")
	require.NoError(t, err)
	assert.Equal(t, []apigen.CatalogModel{{Id: "llama-4", Efforts: []apigen.CatalogModelEfforts{}}}, reloaded.Models)
	tested, err := f.api.TestConnection(developer, apigen.TestConnectionRequestObject{Name: "local-team", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, []apigen.ConnectionProbe{{Service: "", Ok: true}}, tested.(apigen.TestConnection200JSONResponse).Services)

	_, err = f.store.UpdateApp(t.Context(), app.Id, func(a *connection.App) error {
		a.Status, a.StatusReason = connection.AppStatusInvalid, "the provider rejected the key (401)"
		return nil
	})
	require.NoError(t, err)
	conn, err := f.getConnection(developer, "ops", "local-team")
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusNeedsReconnect, conn.Status)
	assert.Contains(t, valueOf(conn.StatusReason), "401")

	_, err = f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{AppId: app.Id, Body: &apigen.UpdateOAuthAppRequest{
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + "/other")}},
	}})
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "needs the key again")
	resp, err := f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{AppId: app.Id, Body: &apigen.UpdateOAuthAppRequest{Key: new(testModelKey2)}})
	require.NoError(t, err)
	assert.Equal(t, apigen.OAuthAppStatusOk, resp.(apigen.UpdateOAuthApp200JSONResponse).Status)
	conn, err = f.getConnection(developer, "ops", "local-team")
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusConnected, conn.Status)
	reloaded, err = f.reloadModels(developer, "local-team")
	require.NoError(t, err)
	assert.Equal(t, []apigen.CatalogModel{{Id: "qwen-3", Efforts: []apigen.CatalogModelEfforts{}}}, reloaded.Models)

	for _, payload := range []string{mustJSON(t, []any{app, conn, resp, reloaded}), mustJSON(t, f.audit.entries)} {
		for _, secret := range []string{testModelKey, testModelKey2, testModelPath} {
			assert.NotContains(t, payload, secret)
		}
	}
}
