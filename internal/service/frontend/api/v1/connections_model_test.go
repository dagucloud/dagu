// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	testModelKey  = "sk-model-key-value"
	testModelKey2 = "sk-model-key-rotated"
	// testModelPath is a base URL path, which can hold a secret, so no
	// response or audit entry shows it.
	testModelPath = "/v1/path-secret-value"
)

func opsManager() context.Context {
	return asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleManager}}})
}

func (f *connectionsFixture) createModel(ctx context.Context, body *apigen.CreateConnectionRequest) (apigen.Connection, error) {
	body.Provider = new(apigen.CreateConnectionRequestProviderModel)
	resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: body})
	if err := expectResponse[apigen.CreateConnection201JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse)), nil
}

func (f *connectionsFixture) updateModel(ctx context.Context, name string, body *apigen.UpdateConnectionRequest) (apigen.Connection, error) {
	resp, err := f.api.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{Name: name, Params: apigen.UpdateConnectionParams{Workspace: new("ops")}, Body: body})
	if err := expectResponse[apigen.UpdateConnection200JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.UpdateConnection200JSONResponse)), nil
}

// A manager creates a model connection with its own key, and it is
// connected at once. Responses show the preset, each protocol's origin and
// auth form, and when the key was set, never the key or a base URL's path.
// A developer cannot create one.
func TestCreateModelConnection(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	manager := opsManager()

	created, err := f.createModel(manager, &apigen.CreateConnectionRequest{
		Name: "openai-main", Preset: new("openai"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{
			string(connection.ProtocolOpenAIChat): {BaseUrl: new("https://gateway.example.com" + testModelPath)},
		},
		AllowedModels: &[]string{"gpt-5"},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameModel, created.Provider)
	assert.Equal(t, apigen.ConnectionGrantApiKey, created.Grant)
	assert.Empty(t, created.App)
	assert.Equal(t, apigen.ConnectionStatusConnected, created.Status)
	assert.Equal(t, "openai", valueOf(created.Preset))
	assert.Equal(t, map[string]apigen.ModelProtocol{
		string(connection.ProtocolOpenAIChat): {Origin: "https://gateway.example.com", Auth: apigen.ModelAuthBearer},
	}, valueOf(created.Protocols))
	assert.Equal(t, []string{"gpt-5"}, valueOf(created.AllowedModels))
	assert.True(t, valueOf(created.KeySet))
	assert.NotNil(t, created.KeyUpdatedAt)
	cred := f.storedState(t, "openai-main").ModelCredential
	require.NotNil(t, cred)
	assert.Equal(t, testModelKey, cred.Key)
	assert.Equal(t, "https://gateway.example.com"+testModelPath, cred.Endpoints[connection.ProtocolOpenAIChat].BaseURL)

	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "openai-main", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, created, apigen.Connection(got.(apigen.GetConnection200JSONResponse)))
	list, err := f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
	require.NoError(t, err)

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	_, err = f.createModel(developer, &apigen.CreateConnectionRequest{Name: "other", Preset: new("anthropic"), Key: new(testModelKey)})
	requireForbidden(t, err)

	assert.Equal(t, []string{"connection_create"}, auditActions(f.audit))
	assert.Contains(t, f.audit.entries[0].Details, `"key_set":true`)
	assert.Contains(t, f.audit.entries[0].Details, `"origins":{"openai-chat":"https://gateway.example.com"}`)
	for _, payload := range []string{mustJSON(t, []any{created, got, list}), mustJSON(t, f.audit.entries)} {
		assert.NotContains(t, payload, testModelKey)
		assert.NotContains(t, payload, testModelPath)
	}
}

// A model connection takes no field of a token's consumers, needs its key
// for the api_key grant, holds none for the none grant, which only a
// local-model preset takes, and has no token for any route to hand out.
func TestModelConnectionRefusals(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	manager := opsManager()
	app := f.createApp(t, f.admin())

	for name, body := range map[string]*apigen.CreateConnectionRequest{
		"no-key":       {Preset: new("anthropic")},
		"blank-key":    {Preset: new("anthropic"), Key: new("  ")},
		"control-key":  {Preset: new("anthropic"), Key: new("sk\x00key")},
		"export":       {Preset: new("anthropic"), Key: new(testModelKey), AllowTokenExport: new(true)},
		"app":          {Preset: new("anthropic"), Key: new(testModelKey), App: &app.Id},
		"services":     {Preset: new("anthropic"), Key: new(testModelKey), Services: []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}}},
		"bound-hosts":  {Preset: new("anthropic"), Key: new(testModelKey), BoundHosts: &[]string{"api.anthropic.com"}},
		"no-preset":    {Key: new(testModelKey)},
		"none-cloud":   {Preset: new("anthropic"), Grant: new(apigen.CreateConnectionRequestGrantNone)},
		"none-key":     {Preset: new("ollama"), Grant: new(apigen.CreateConnectionRequestGrantNone), Key: new(testModelKey)},
		"oauth-grant":  {Preset: new("anthropic"), Key: new(testModelKey), Grant: new(apigen.CreateConnectionRequestGrantAuthorizationCode)},
		"plain-http":   {Preset: new("anthropic"), Key: new(testModelKey), Protocols: &map[string]apigen.ModelProtocolRequest{"anthropic-messages": {BaseUrl: new("http://api.anthropic.com")}}},
		"duplicate-id": {Preset: new("anthropic"), Key: new(testModelKey), AllowedModels: &[]string{"a", "a"}},
	} {
		body.Name = name
		_, err := f.createModel(manager, body)
		requireStatus(t, http.StatusBadRequest, err)
		_, err = f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: name})
		require.ErrorIs(t, err, connection.ErrNotFound, "%s: a refused create stores nothing", name)
	}
	// A key belongs to a model connection alone.
	resp, err := f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: &apigen.CreateConnectionRequest{
		Name: "google-key", App: &app.Id, Key: new(testModelKey),
		Services: []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}},
	}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CreateConnection201JSONResponse](resp, err))
	f.createConnection(t, f.admin(), "ops", "google", app.Id)
	_, err = f.updateModel(manager, "google", &apigen.UpdateConnectionRequest{Key: new(testModelKey)})
	requireStatus(t, http.StatusBadRequest, err)

	local, err := f.createModel(manager, &apigen.CreateConnectionRequest{Name: "local", Preset: new("ollama"), Grant: new(apigen.CreateConnectionRequestGrantNone)})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusConnected, local.Status)
	assert.False(t, valueOf(local.KeySet))
	assert.Len(t, valueOf(local.Protocols), 3)
	_, err = f.createModel(manager, &apigen.CreateConnectionRequest{Name: "main", Preset: new("anthropic"), Key: new(testModelKey)})
	require.NoError(t, err)

	params := apigen.FetchConnectionTokenParams{Workspace: new("ops")}
	fetched, err := f.api.FetchConnectionToken(manager, apigen.FetchConnectionTokenRequestObject{Name: "main", Params: params})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.FetchConnectionToken200JSONResponse](fetched, err))
	started, err := f.api.StartConnectionAuthorization(manager, apigen.StartConnectionAuthorizationRequestObject{
		Name: "main", Params: apigen.StartConnectionAuthorizationParams{Workspace: new("ops")},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.StartConnectionAuthorization200JSONResponse](started, err))
	for _, payload := range []string{mustJSON(t, []any{fetched, started}), mustJSON(t, f.audit.entries)} {
		assert.NotContains(t, payload, testModelKey)
	}
}

// A new key rotates the stored one, and a blank key keeps it. A change of
// a base URL needs the key again, and its audit entry records the origin
// the key went to before, never the key.
func TestUpdateModelConnection(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	manager := opsManager()
	created, err := f.createModel(manager, &apigen.CreateConnectionRequest{Name: "router", Preset: new("openrouter"), Key: new(testModelKey)})
	require.NoError(t, err)

	kept, err := f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{Key: new(" "), AllowedModels: &[]string{"anthropic/claude-sonnet-4.6"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"anthropic/claude-sonnet-4.6"}, valueOf(kept.AllowedModels))
	assert.Equal(t, created.KeyUpdatedAt, kept.KeyUpdatedAt)
	assert.Equal(t, testModelKey, f.storedState(t, "router").ModelCredential.Key)
	assert.Contains(t, f.audit.entries[len(f.audit.entries)-1].Details, `"key_set":false`)

	moved := &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new("https://proxy.example.com" + testModelPath)}}
	_, err = f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{Protocols: moved})
	requireStatus(t, http.StatusBadRequest, err)
	assert.Len(t, f.storedState(t, "router").ModelCredential.Endpoints, 3, "a refused change keeps the stored URLs")

	rotated, err := f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{Protocols: moved, Key: new(testModelKey2)})
	require.NoError(t, err)
	assert.Equal(t, map[string]apigen.ModelProtocol{
		"openai-chat": {Origin: "https://proxy.example.com", Auth: apigen.ModelAuthBearer},
	}, valueOf(rotated.Protocols))
	assert.True(t, valueOf(rotated.KeySet))
	assert.Equal(t, testModelKey2, f.storedState(t, "router").ModelCredential.Key)

	// A model connection takes none of the fields of a token's consumers.
	_, err = f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{AllowTokenExport: new(true)})
	requireStatus(t, http.StatusBadRequest, err)
	_, err = f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{BoundHosts: &[]string{"evil.example.com"}})
	requireStatus(t, http.StatusBadRequest, err)

	last := f.audit.entries[len(f.audit.entries)-1]
	assert.Equal(t, "connection_update", last.Action)
	assert.Contains(t, last.Details, `"previous_origins":{"anthropic-messages":"https://openrouter.ai"`)
	assert.Contains(t, last.Details, `"origins":{"openai-chat":"https://proxy.example.com"}`)
	assert.Contains(t, last.Details, `"key_set":true`)

	// An empty map resets the connection to every protocol of its preset,
	// whose base URLs are new to the stored key, so it needs the key again.
	_, err = f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{Protocols: &map[string]apigen.ModelProtocolRequest{}})
	requireStatus(t, http.StatusBadRequest, err)
	reset, err := f.updateModel(manager, "router", &apigen.UpdateConnectionRequest{Protocols: &map[string]apigen.ModelProtocolRequest{}, Key: new(testModelKey2)})
	require.NoError(t, err)
	assert.Equal(t, map[string]apigen.ModelProtocol{
		"anthropic-messages": {Origin: "https://openrouter.ai", Auth: apigen.ModelAuthBearer},
		"openai-chat":        {Origin: "https://openrouter.ai", Auth: apigen.ModelAuthBearer},
		"openai-responses":   {Origin: "https://openrouter.ai", Auth: apigen.ModelAuthBearer},
	}, valueOf(reset.Protocols))
	for _, payload := range []string{mustJSON(t, []any{kept, rotated, reset}), mustJSON(t, f.audit.entries)} {
		assert.NotContains(t, payload, testModelKey)
		assert.NotContains(t, payload, testModelKey2)
		assert.NotContains(t, payload, testModelPath)
	}
}

// A create whose key cannot be saved removes the record again, so no
// connection is left without its key, and records no create.
func TestCreateModelConnectionRollsBack(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	f.states.fail(errors.New("disk full"))

	_, err := f.createModel(opsManager(), &apigen.CreateConnectionRequest{Name: "main", Preset: new("anthropic"), Key: new(testModelKey)})
	require.ErrorContains(t, err, "disk full")
	assert.NotContains(t, err.Error(), testModelKey)
	_, err = f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "main"})
	require.ErrorIs(t, err, connection.ErrNotFound)
	assert.Empty(t, auditActionsOf(f.audit, "connection_create"))
}

func (f *connectionsFixture) reloadModels(ctx context.Context, name string) (apigen.ModelCatalog, error) {
	resp, err := f.api.ReloadConnectionModels(ctx, apigen.ReloadConnectionModelsRequestObject{Name: name, Params: apigen.ReloadConnectionModelsParams{Workspace: new("ops")}})
	if err := expectResponse[apigen.ReloadConnectionModels200JSONResponse](resp, err); err != nil {
		return apigen.ModelCatalog{}, err
	}
	return apigen.ModelCatalog(resp.(apigen.ReloadConnectionModels200JSONResponse)), nil
}

func (f *connectionsFixture) getModels(ctx context.Context, name string) (apigen.ModelCatalog, error) {
	resp, err := f.api.GetConnectionModels(ctx, apigen.GetConnectionModelsRequestObject{Name: name, Params: apigen.GetConnectionModelsParams{Workspace: new("ops")}})
	if err := expectResponse[apigen.GetConnectionModels200JSONResponse](resp, err); err != nil {
		return apigen.ModelCatalog{}, err
	}
	return apigen.ModelCatalog(resp.(apigen.GetConnectionModels200JSONResponse)), nil
}

// requireCatalogError waits until the catalog of the connection name holds
// the error of a failed read, so that the read has saved it.
func requireCatalogError(t *testing.T, f *connectionsFixture, ctx context.Context, name string) {
	t.Helper()
	require.Eventually(t, func() bool {
		catalog, err := f.getModels(ctx, name)
		return err == nil && catalog.Error != nil
	}, 5*time.Second, 20*time.Millisecond, "the read of %q ends with an error", name)
}

// A developer reloads a model connection's catalog from its provider, and
// the catalog route returns it without calling the provider. Test reads
// the models too. A key that the provider rejects keeps the last good
// models, records the error, and leaves the connection connected. No
// response or audit entry holds the key or the base URL's path. A change
// that keeps the credential reads nothing.
func TestModelCatalogRoutes(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != testModelPath+"/models" || r.Header.Get("Authorization") != "Bearer "+testModelKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"llama-4"},{"id":"qwen-3"}]}`)
	}))
	t.Cleanup(provider.Close)
	f := newConnectionsFixtureWith(t, true)
	manager := opsManager()
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	_, err := f.createModel(manager, &apigen.CreateConnectionRequest{
		Name: "local", Preset: new("vllm"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + testModelPath)}},
	})
	require.NoError(t, err)

	reloaded, err := f.reloadModels(developer, "local")
	require.NoError(t, err)
	assert.Equal(t, []apigen.CatalogModel{{Id: "llama-4", Efforts: []apigen.CatalogModelEfforts{}}, {Id: "qwen-3", Efforts: []apigen.CatalogModelEfforts{}}}, reloaded.Models)
	assert.NotNil(t, reloaded.RefreshedAt)
	assert.Nil(t, reloaded.Error)
	before := calls.Load()
	stored, err := f.getModels(developer, "local")
	require.NoError(t, err)
	assert.Equal(t, reloaded.Models, stored.Models)
	assert.WithinDuration(t, *reloaded.RefreshedAt, valueOf(stored.RefreshedAt), 0)
	assert.Equal(t, before, calls.Load(), "the catalog route calls no provider")

	tested, err := f.api.TestConnection(developer, apigen.TestConnectionRequestObject{Name: "local", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, []apigen.ConnectionProbe{{Service: "", Ok: true}}, tested.(apigen.TestConnection200JSONResponse).Services)
	assert.Greater(t, calls.Load(), before, "Test reads the models")

	before = calls.Load()
	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{AllowedModels: &[]string{"llama-4"}})
	require.NoError(t, err)
	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + testModelPath)}},
	})
	require.NoError(t, err)
	assert.Equal(t, before, calls.Load(), "a change that keeps the credential reads nothing")

	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{Key: new(testModelKey2)})
	require.NoError(t, err)
	rejected, err := f.reloadModels(developer, "local")
	require.NoError(t, err)
	assert.Equal(t, reloaded.Models, rejected.Models, "a failed read keeps the last good models")
	assert.Contains(t, valueOf(rejected.Error), "401")
	assert.Equal(t, connection.TokenStatusConnected, f.storedState(t, "local").Status, "a catalog's 401 changes no status")

	var reloads []string
	for _, entry := range f.audit.entries {
		if entry.Action == "connection_models_reload" {
			reloads = append(reloads, entry.Details)
		}
	}
	require.Len(t, reloads, 2)
	assert.Contains(t, reloads[0], `"ok":true`)
	assert.Contains(t, reloads[1], `"ok":false`)
	for _, payload := range []string{mustJSON(t, []any{reloaded, stored, tested, rejected}), mustJSON(t, f.audit.entries)} {
		for _, secret := range []string{testModelKey, testModelKey2, testModelPath} {
			assert.NotContains(t, payload, secret)
		}
	}

}

// A PATCH reads the models only when it wrote a new credential itself: not
// for a connection that has no catalog yet, as one from before catalogs,
// and not after a rotation by another writer.
func TestModelPatchRefresh(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"data":[{"id":"llama-4"}]}`)
	}))
	t.Cleanup(provider.Close)
	f := newConnectionsFixtureWith(t, true)
	manager := opsManager()
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIChat: {BaseURL: provider.URL + "/v1", Auth: connection.AuthBearer},
	}
	conn, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "local", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "vllm", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	setKey := func(key string) {
		_, err := f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
			st.Status = connection.TokenStatusConnected
			st.ModelCredential = &connection.ModelCredential{Key: key, Endpoints: endpoints}
			st.Generation++
			return nil
		})
		require.NoError(t, err)
	}
	setKey(testModelKey)

	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{AllowedModels: &[]string{"llama-4"}})
	require.NoError(t, err)
	setKey(testModelKey2)
	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{AllowedModels: &[]string{}})
	require.NoError(t, err)
	assert.Zero(t, calls.Load(), "no PATCH wrote a credential")

	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{Key: new(testModelKey)})
	require.NoError(t, err)
	_, err = f.reloadModels(manager, "local")
	require.NoError(t, err)
	assert.Positive(t, calls.Load(), "a new key reads the models")
}

// A reload whose client leaves before the read ends still waits for it,
// and is audited once with its outcome.
func TestModelReloadAuditedAfterDisconnect(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = io.WriteString(w, `{"data":[{"id":"llama-4"}]}`)
	}))
	t.Cleanup(provider.Close)
	f := newConnectionsFixtureWith(t, true)
	_, err := f.createModel(opsManager(), &apigen.CreateConnectionRequest{
		Name: "local", Preset: new("vllm"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(provider.URL + "/v1")}},
	})
	require.NoError(t, err)
	reloads := func() []string {
		var details []string
		for _, entry := range f.audit.entries {
			if entry.Action == "connection_models_reload" {
				details = append(details, entry.Details)
			}
		}
		return details
	}

	// The create's read waits for the provider, and the reload joins it;
	// the client leaves once the reload has started.
	ctx, cancel := context.WithCancel(opsManager())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.reloadModels(ctx, "local")
		done <- err
	}()
	time.AfterFunc(50*time.Millisecond, cancel)
	select {
	case err := <-done:
		t.Fatalf("the reload answered before its read ended: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	assert.Empty(t, reloads())
	close(release)
	require.NoError(t, <-done)
	require.Len(t, reloads(), 1)
	assert.Contains(t, reloads()[0], `"ok":true`)
}

// A connection with no models URL has no catalog: one of another provider,
// and one of custom that sets none.
func TestModelCatalogRefusals(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixtureWith(t, true)
	manager := opsManager()
	_, err := f.createModel(manager, &apigen.CreateConnectionRequest{
		Name: "custom", Preset: new("custom"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new("https://models.example.com/v1"), Auth: new(apigen.ModelAuthBearer)}},
	})
	require.NoError(t, err)
	f.createConnection(t, f.admin(), "ops", "google", f.createApp(t, f.admin()).Id)

	for _, name := range []string{"custom", "google"} {
		_, err := f.getModels(manager, name)
		requireStatus(t, http.StatusBadRequest, err)
		_, err = f.reloadModels(manager, name)
		requireStatus(t, http.StatusBadRequest, err)
	}
	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "custom", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.TestConnection200JSONResponse](tested, err))
}

// A custom connection reads its catalog at its models URL, on a host apart
// from its base URL's, with the auth of the protocol it names. Responses and
// audit entries show only the URL's origin, and a model ID that echoes the
// URL's path is dropped. A new models URL needs the key again, a change
// reads it with the new key, its protocol must stay one that the
// connection serves, and a blank URL removes it. Another preset refuses a
// models URL, even a blank one.
func TestCustomModelsURL(t *testing.T) {
	t.Parallel()
	const modelsPath = "/catalog-secret-value/models"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != modelsPath || r.Header.Get("X-Api-Key") != testModelKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"llama-4"},{"id":"echo/catalog-secret-value"}],"has_more":false}`)
	}))
	t.Cleanup(provider.Close)
	// other serves the models URL that a change moves to, for the key that
	// the change rotates to.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Header.Get("X-Api-Key") != testModelKey2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"qwen-3"}],"has_more":false}`)
	}))
	t.Cleanup(other.Close)
	f := newConnectionsFixtureWith(t, true)
	manager := opsManager()
	protocols := map[string]apigen.ModelProtocolRequest{
		"anthropic-messages": {BaseUrl: new("https://gateway.example.com/v1"), Auth: new(apigen.ModelAuthXApiKey)},
		"openai-chat":        {BaseUrl: new("https://gateway.example.com/v1"), Auth: new(apigen.ModelAuthBearer)},
	}
	modelsURL := &apigen.ModelsUrlRequest{Url: provider.URL + modelsPath, Protocol: new(apigen.ModelProtocolNameAnthropicMessages)}

	for name, body := range map[string]*apigen.CreateConnectionRequest{
		"preset":      {Preset: new("anthropic"), ModelsUrl: modelsURL},
		"no-protocol": {Preset: new("custom"), Protocols: &protocols, ModelsUrl: &apigen.ModelsUrlRequest{Url: provider.URL + modelsPath}},
		"unserved":    {Preset: new("custom"), Protocols: &protocols, ModelsUrl: &apigen.ModelsUrlRequest{Url: provider.URL + modelsPath, Protocol: new(apigen.ModelProtocolNameOpenaiResponses)}},
		"query":       {Preset: new("custom"), Protocols: &protocols, ModelsUrl: &apigen.ModelsUrlRequest{Url: provider.URL + modelsPath + "?key=1", Protocol: new(apigen.ModelProtocolNameAnthropicMessages)}},
	} {
		body.Name, body.Key = name, new(testModelKey)
		_, err := f.createModel(manager, body)
		requireStatus(t, http.StatusBadRequest, err)
	}

	created, err := f.createModel(manager, &apigen.CreateConnectionRequest{
		Name: "custom", Preset: new("custom"), Key: new(testModelKey), Protocols: &protocols, ModelsUrl: modelsURL,
	})
	require.NoError(t, err)
	assert.Equal(t, &apigen.ModelsUrl{Origin: provider.URL, Protocol: apigen.ModelProtocolNameAnthropicMessages}, created.ModelsUrl)
	assert.Equal(t, connection.CustomModelsURL{URL: provider.URL + modelsPath, Protocol: connection.ProtocolAnthropicMessages},
		f.storedState(t, "custom").ModelCredential.ModelsURL)

	reloaded, err := f.reloadModels(manager, "custom")
	require.NoError(t, err)
	assert.Nil(t, reloaded.Error)
	assert.Equal(t, []apigen.CatalogModel{{Id: "llama-4", Efforts: []apigen.CatalogModelEfforts{}}}, reloaded.Models)

	moved := &apigen.ModelsUrlRequest{Url: other.URL + "/models", Protocol: new(apigen.ModelProtocolNameAnthropicMessages)}
	_, err = f.updateModel(manager, "custom", &apigen.UpdateConnectionRequest{ModelsUrl: moved})
	requireStatus(t, http.StatusBadRequest, err)
	_, err = f.updateModel(manager, "custom", &apigen.UpdateConnectionRequest{
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": protocols["openai-chat"]},
	})
	requireStatus(t, http.StatusBadRequest, err)
	assert.Equal(t, provider.URL+modelsPath, f.storedState(t, "custom").ModelCredential.ModelsURL.URL, "a refused change keeps the models URL")

	movedConn, err := f.updateModel(manager, "custom", &apigen.UpdateConnectionRequest{ModelsUrl: moved, Key: new(testModelKey2)})
	require.NoError(t, err)
	assert.Equal(t, &apigen.ModelsUrl{Origin: other.URL, Protocol: apigen.ModelProtocolNameAnthropicMessages}, movedConn.ModelsUrl)
	last := f.audit.entries[len(f.audit.entries)-1]
	assert.Contains(t, last.Details, `"models_url":"`+provider.URL+`"`)
	assert.Contains(t, last.Details, `"models_url":"`+other.URL+`"`)
	require.Eventually(t, func() bool {
		catalog, err := f.getModels(manager, "custom")
		return err == nil && len(catalog.Models) == 1 && catalog.Models[0].Id == "qwen-3"
	}, 5*time.Second, 20*time.Millisecond, "the change reads the new models URL with the new key")

	// A change of the path alone records the origin it replaced too.
	_, err = f.updateModel(manager, "custom", &apigen.UpdateConnectionRequest{
		ModelsUrl: &apigen.ModelsUrlRequest{Url: other.URL + "/v2/models", Protocol: new(apigen.ModelProtocolNameAnthropicMessages)}, Key: new(testModelKey2),
	})
	require.NoError(t, err)
	last = f.audit.entries[len(f.audit.entries)-1]
	assert.Contains(t, last.Details, `"previous_origins":{`)
	assert.NotContains(t, last.Details, "/v2/models")
	// The change reads the new path in the background, which other refuses.
	// Waiting for that read keeps it from writing after the test ends.
	requireCatalogError(t, f, manager, "custom")

	_, err = f.createModel(manager, &apigen.CreateConnectionRequest{
		Name: "local", Preset: new("vllm"), Key: new(testModelKey),
		Protocols: &map[string]apigen.ModelProtocolRequest{"openai-chat": {BaseUrl: new(other.URL + "/v1")}},
	})
	require.NoError(t, err)
	requireCatalogError(t, f, manager, "local")
	_, err = f.updateModel(manager, "local", &apigen.UpdateConnectionRequest{ModelsUrl: &apigen.ModelsUrlRequest{Url: ""}})
	requireStatus(t, http.StatusBadRequest, err)

	removed, err := f.updateModel(manager, "custom", &apigen.UpdateConnectionRequest{ModelsUrl: &apigen.ModelsUrlRequest{Url: ""}})
	require.NoError(t, err)
	assert.Nil(t, removed.ModelsUrl)
	_, err = f.getModels(manager, "custom")
	requireStatus(t, http.StatusBadRequest, err)

	for _, payload := range []string{mustJSON(t, []any{created, reloaded, movedConn, removed}), mustJSON(t, f.audit.entries)} {
		for _, secret := range []string{modelsPath, "/v2/models", testModelKey, testModelKey2} {
			assert.NotContains(t, payload, secret)
		}
	}
}
