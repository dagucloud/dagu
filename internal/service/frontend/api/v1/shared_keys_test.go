// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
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

func (f *connectionsFixture) share(ctx context.Context, appID string, namespaces ...string) ([]string, error) {
	resp, err := f.api.ShareOAuthApp(ctx, apigen.ShareOAuthAppRequestObject{AppId: appID, Body: &apigen.ShareOAuthAppRequest{Namespaces: &namespaces}})
	if err := expectResponse[apigen.ShareOAuthApp200JSONResponse](resp, err); err != nil {
		return nil, err
	}
	return resp.(apigen.ShareOAuthApp200JSONResponse).Namespaces, nil
}

func (f *connectionsFixture) getConnection(ctx context.Context, ws, name string) (apigen.Connection, error) {
	resp, err := f.api.GetConnection(ctx, apigen.GetConnectionRequestObject{Name: name, Params: apigen.GetConnectionParams{Workspace: &ws}})
	if err := expectResponse[apigen.GetConnection200JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.GetConnection200JSONResponse)), nil
}

// An admin adds a shared key and shares it with namespaces. Each gets a
// connected connection of the key's name that holds no key and shows the
// key's preset and name, and the share list names them. A namespace with a
// connection of the name, also one on the key, refuses the share, named,
// and a missing namespace refuses it too. No response or audit entry holds
// the key.
func TestShareSharedKey(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	registerNamespace(t, f.dataDir, "dev")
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
	shared, err := f.share(admin, app.Id, "ops", "default")
	require.NoError(t, err)
	assert.Equal(t, []string{"ops", "default"}, shared)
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

	listed, err := f.api.ListOAuthAppShares(admin, apigen.ListOAuthAppSharesRequestObject{AppId: app.Id})
	require.NoError(t, err)
	assert.Equal(t, apigen.ListOAuthAppShares200JSONResponse{All: false, Namespaces: []string{"default", "ops"}, Projects: []string{"default", "ops"}}, listed)

	_, err = f.share(admin, app.Id, "ops")
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "ops")
	_, err = f.api.ShareOAuthApp(admin, apigen.ShareOAuthAppRequestObject{AppId: app.Id, Body: &apigen.ShareOAuthAppRequest{All: new(true)}})
	requireStatus(t, http.StatusConflict, err)
	_, err = f.share(admin, app.Id, "dev", "absent")
	requireStatus(t, http.StatusBadRequest, err)

	_, err = f.api.CreateConnection(admin, apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: new("dev")},
		Body:   &apigen.CreateConnectionRequest{Name: "openai-team", Provider: new(apigen.CreateConnectionRequestProviderModel), Preset: new("openai"), Key: new(testModelKey2)},
	})
	require.NoError(t, err)
	_, err = f.share(admin, app.Id, "ops", "dev")
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "dev")

	_, err = f.getConnection(admin, "dev", "openai-team")
	require.NoError(t, err)
	assert.Equal(t, []string{"oauth_app_create", "oauth_app_share", "connection_create"}, auditActions(f.audit))
	for _, payload := range []string{mustJSON(t, []any{app, conn}), mustJSON(t, f.audit.entries)} {
		assert.NotContains(t, payload, testModelKey)
	}
}

// Clients of releases with projects, which also share with workspaces
// while namespaces are off, name the list projects.
func TestShareSharedKeyUnderProjects(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app, err := f.createSharedKey(admin, &apigen.CreateOAuthAppRequest{Name: "openai-team", Preset: new("openai"), Key: new(testModelKey)})
	require.NoError(t, err)

	_, err = f.api.ShareOAuthApp(admin, apigen.ShareOAuthAppRequestObject{AppId: app.Id, Body: &apigen.ShareOAuthAppRequest{
		Namespaces: &[]string{"ops"}, Projects: &[]string{"global"},
	}})
	requireStatus(t, http.StatusBadRequest, err)

	resp, err := f.api.ShareOAuthApp(admin, apigen.ShareOAuthAppRequestObject{AppId: app.Id, Body: &apigen.ShareOAuthAppRequest{Projects: &[]string{"ops"}}})
	require.NoError(t, err)
	assert.Equal(t, apigen.ShareOAuthApp200JSONResponse{Namespaces: []string{"ops"}, Projects: []string{"ops"}}, resp)

	// The audit entry keeps the key that earlier releases wrote.
	shared := f.audit.entries[len(f.audit.entries)-1]
	require.Equal(t, "oauth_app_share", shared.Action)
	assert.Contains(t, shared.Details, `"projects":["ops"]`)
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

// statusSink keeps the status of a gateway response.
type statusSink struct{ status int }

func (s *statusSink) Head(_ context.Context, status int, _ http.Header) error {
	s.status = status
	return nil
}

func (*statusSink) Write(context.Context, []byte) error { return nil }

// While namespaces are on, a key shared with two namespaces serves both. A 401
// through the gateway to a connection of one sets the key invalid, which
// both connections show; a rotation brings both back, and the gateway sends
// the new key. The key's one catalog, read in one namespace, is the stored
// catalog of the model choices. A key shared with all namespaces reaches a
// namespace created later, and the share list names the namespaces.
func TestSharedKeyInNamespaces(t *testing.T) {
	t.Parallel()
	var accepted atomic.Value
	accepted.Store(testModelKey)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accepted.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"llama-4"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(provider.Close)
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true })
	post := func(path string, body any, status int, into any) {
		t.Helper()
		resp := server.Client().Post(path, body).WithBearerToken(token).ExpectStatus(status).Send(t)
		if into != nil {
			resp.Unmarshal(t, into)
		}
	}
	connectionStatus := func(namespace, name string) apigen.ConnectionStatus {
		t.Helper()
		var conn apigen.Connection
		server.Client().Get("/api/v1/connections/"+name+"?namespace="+namespace).WithBearerToken(token).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &conn)
		return conn.Status
	}
	catalog := func(name string) apigen.ModelCatalog {
		t.Helper()
		var models apigen.ModelCatalog
		server.Client().Get("/api/v1/connections/"+name+"/models?namespace=infra").WithBearerToken(token).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &models)
		return models
	}
	keyRequest := func(name string) apigen.CreateOAuthAppRequest {
		return apigen.CreateOAuthAppRequest{
			Name: name, Provider: apigen.CreateOAuthAppRequestProviderModel, Preset: new("vllm"), Key: new(testModelKey),
			Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + "/v1")}},
		}
	}

	var app apigen.OAuthApp
	post("/api/v1/oauth-apps", keyRequest("local-team"), http.StatusCreated, &app)
	assert.Nil(t, app.ClientId)
	var shared apigen.ShareOAuthAppResponse
	post("/api/v1/oauth-apps/"+app.Id+"/shares", apigen.ShareOAuthAppRequest{Namespaces: &[]string{"default", "infra"}}, http.StatusOK, &shared)
	assert.Equal(t, []string{"default", "infra"}, shared.Namespaces)
	post("/api/v1/oauth-apps/"+app.Id+"/shares", apigen.ShareOAuthAppRequest{Namespaces: &[]string{"payments", "missing"}}, http.StatusBadRequest, nil)

	var reloaded apigen.ModelCatalog
	post("/api/v1/connections/local-team/models/reload?namespace=infra", nil, http.StatusOK, &reloaded)
	require.Len(t, reloaded.Models, 1)
	assert.Equal(t, "llama-4", reloaded.Models[0].Id)
	var choices apigen.ModelChoiceListResponse
	server.Client().Get(modelChoicesPath("infra", "report", "chat.completion")).WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &choices)
	require.Len(t, choices.Connections, 1)
	assert.Equal(t, "local-team", choices.Connections[0].Name)
	require.Len(t, choices.Connections[0].Models, 1)
	assert.Equal(t, "llama-4", choices.Connections[0].Models[0].Id)

	stores := persisfile.NewServerStores(server.Config)
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	keys, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	gateway, err := aigateway.New(aigateway.Config{Keys: keys})
	require.NoError(t, err)
	callGateway := func() int {
		t.Helper()
		conn, err := store.Get(server.Context, connection.Key{Workspace: "infra", Name: "local-team"})
		require.NoError(t, err)
		body := `{"model":"llama-4"}`
		sink := &statusSink{}
		_, failure := gateway.Do(server.Context, aigateway.Request{
			Connection: conn, Protocol: connection.ProtocolOpenAIChat, Method: http.MethodPost, Path: "/chat/completions",
			Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: int64(len(body)), Body: strings.NewReader(body),
		}, sink)
		require.Nil(t, failure)
		return sink.status
	}

	accepted.Store(testModelKey2)
	assert.Equal(t, http.StatusUnauthorized, callGateway())
	assert.Equal(t, apigen.ConnectionStatusNeedsReconnect, connectionStatus("infra", "local-team"))
	assert.Equal(t, apigen.ConnectionStatusNeedsReconnect, connectionStatus("default", "local-team"))
	rotatedAt := time.Now()
	resp := server.Client().Patch("/api/v1/oauth-apps/"+app.Id, apigen.UpdateOAuthAppRequest{Key: new(testModelKey2)}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var rotated apigen.OAuthApp
	resp.Unmarshal(t, &rotated)
	assert.Equal(t, apigen.OAuthAppStatusOk, rotated.Status)
	assert.Equal(t, apigen.ConnectionStatusConnected, connectionStatus("infra", "local-team"))
	assert.Equal(t, apigen.ConnectionStatusConnected, connectionStatus("default", "local-team"))
	assert.Equal(t, http.StatusOK, callGateway(), "the gateway sends the new key")
	// The new key's models are read in the background. Waiting for that
	// read, and for the one of the key created below, keeps them from
	// writing after the test ends.
	require.Eventually(t, func() bool {
		refreshed := catalog("local-team").RefreshedAt
		return refreshed != nil && refreshed.After(rotatedAt)
	}, 5*time.Second, 20*time.Millisecond)

	var everyone apigen.OAuthApp
	post("/api/v1/oauth-apps", keyRequest("everyone"), http.StatusCreated, &everyone)
	post("/api/v1/oauth-apps/"+everyone.Id+"/shares", apigen.ShareOAuthAppRequest{All: new(true)}, http.StatusOK, &shared)
	assert.ElementsMatch(t, []string{"default", "payments", "infra"}, shared.Namespaces)
	post("/api/v1/oauth-apps/"+app.Id+"/shares", apigen.ShareOAuthAppRequest{All: new(true)}, http.StatusConflict, nil)
	post("/api/v1/namespaces", apigen.CreateNamespaceRequest{Name: "ops"}, http.StatusCreated, nil)
	require.Eventually(t, func() bool {
		return server.Client().Get("/api/v1/connections/everyone?namespace=ops").WithBearerToken(token).Send(t).Response.StatusCode() == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond)
	var shares apigen.OAuthAppShares
	server.Client().Get("/api/v1/oauth-apps/"+everyone.Id+"/shares").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &shares)
	assert.Equal(t, apigen.OAuthAppShares{All: true, Namespaces: []string{"default", "infra", "ops", "payments"}, Projects: []string{"default", "infra", "ops", "payments"}}, shares)

	server.Client().Delete("/api/v1/oauth-apps/" + app.Id).WithBearerToken(token).ExpectStatus(http.StatusConflict).Send(t)
	// The provider refuses the key of everyone.
	require.Eventually(t, func() bool { return catalog("everyone").Error != nil }, 5*time.Second, 20*time.Millisecond)
}
