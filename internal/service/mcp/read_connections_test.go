// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/google"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	testConnectionSecret       = "client-secret-value"
	testConnectionRefreshToken = "refresh-token-value"
	testConnectionAccessToken  = "access-token-value"
)

// The connection targets show a workspace's connections to its viewers,
// tools from the saved catalog only to developers, and no secret to
// anyone. A user without the workspace sees none of it.
func TestReadConnections(t *testing.T) {
	svc, store := newConnectionReadFixture(t)
	opsRole := func(role auth.Role) context.Context {
		return auth.WithUser(context.Background(), &auth.User{
			ID: "cloud:" + string(role), Username: string(role), Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
			WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: role}}},
		})
	}
	viewer, developer := opsRole(auth.RoleViewer), opsRole(auth.RoleDeveloper)

	conn, err := store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Account = "ops@example.com"
		st.RefreshToken = testConnectionRefreshToken
		st.AccessTokens = map[string]connection.AccessToken{"": {Token: testConnectionAccessToken, ExpiresAt: time.Now().Add(time.Hour)}}
		return nil
	})
	require.NoError(t, err)
	// A catalog older than the reader's freshness window, which a live
	// listing would replace.
	_, err = store.SaveCatalog(t.Context(), conn, &connection.Catalog{
		Service: "gmail", ListedAt: time.Now().Add(-time.Hour),
		Tools: []connection.Tool{{Name: "search_threads", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	})
	require.NoError(t, err)

	failed, listed := readConnectionTarget(t, viewer, svc, map[string]any{"target": readTargetConnections, "workspace": "ops", "query": "perPage=10"})
	require.False(t, failed, listed)
	items := listed["data"].(map[string]any)["items"].([]any)
	require.Len(t, items, 1)
	assert.EqualValues(t, 1, listed["data"].(map[string]any)["pagination"].(map[string]any)["totalRecords"])
	item := items[0].(map[string]any)
	assert.Equal(t, "work", item["name"])
	assert.Equal(t, "google", item["provider"])
	assert.Equal(t, "connected", item["status"])
	assert.Equal(t, "ops@example.com", item["account"])
	assert.Equal(t, []any{}, item["boundHosts"])
	assert.NotContains(t, item, "tools")

	failed, developerRead := readConnectionTarget(t, developer, svc, map[string]any{"target": readTargetConnection, "name": "work", "workspace": "ops"})
	require.False(t, failed, developerRead)
	data := developerRead["data"].(map[string]any)
	servers := data["tools"].([]any)
	require.Len(t, servers, 1)
	gmail := servers[0].(map[string]any)
	assert.Equal(t, "gmail", gmail["server"])
	assert.Equal(t, "search_threads", gmail["tools"].([]any)[0].(map[string]any)["name"])

	failed, read := readConnectionTarget(t, viewer, svc, map[string]any{"target": readTargetConnection, "name": "work", "workspace": "ops"})
	require.False(t, failed, read)
	data = read["data"].(map[string]any)
	assert.NotContains(t, data, "tools")
	assert.Equal(t, toolsNeedDeveloper, data["toolsOmitted"])

	for _, output := range []map[string]any{listed, developerRead, read} {
		payload, err := json.Marshal(output)
		require.NoError(t, err)
		for _, secret := range []string{testConnectionSecret, testConnectionRefreshToken, testConnectionAccessToken} {
			assert.NotContains(t, string(payload), secret)
		}
	}

	outsider := auth.WithUser(context.Background(), &auth.User{
		ID: "cloud:outsider", Username: "outsider", Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "sales", Role: auth.RoleDeveloper}}},
	})
	// A hidden workspace reads as not found, so it is not revealed.
	for _, args := range []map[string]any{
		{"target": readTargetConnections, "workspace": "ops"},
		{"target": readTargetConnection, "name": "work", "workspace": "ops"},
	} {
		failed, output := callReadTool(t, outsider, svc, args)
		assert.True(t, failed)
		assert.Equal(t, readErrorResourceNotFound, output["code"], args)
	}
}

// While experimental_connections is off, the read tool neither lists nor
// serves the connection targets, and its schema and reference texts do
// not mention them.
func TestConnectionTargetsOff(t *testing.T) {
	t.Parallel()
	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil)
	svc := &Service{api: api}
	ctx := auth.WithUser(context.Background(), auth.NewUser("admin", "", auth.RoleAdmin))

	for _, target := range []string{readTargetConnections, readTargetConnection} {
		failed, output := callReadTool(t, ctx, svc, map[string]any{"target": target, "name": "work"})
		assert.True(t, failed)
		assert.Equal(t, readErrorUnsupportedReadTarget, output["code"], target)
	}

	var schema map[string]any
	require.NoError(t, json.Unmarshal(readToolInputSchema(false), &schema))
	assert.NotContains(t, string(readToolInputSchema(false)), "connection")
	assert.Contains(t, string(readToolInputSchema(true)), `"connections", "connection"`)

	for _, topic := range []string{"authoring", "tools", "read-tool"} {
		ref, ok := referenceByTopic(topic)
		require.True(t, ok)
		off := svc.referenceText(ref)
		for _, mention := range []string{"with.connection", "target=connection", "connections lists", "connection name", "connections (", "connections, and"} {
			assert.NotContains(t, off, mention, topic)
		}
	}
	// Each mention to replace is still in the text, so a reworded reference
	// fails here instead of showing connections while they are off.
	all := ""
	for _, topic := range []string{"authoring", "tools", "read-tool"} {
		ref, _ := referenceByTopic(topic)
		all += ref.text
	}
	for _, r := range withoutConnectionText {
		assert.Contains(t, all, r.with)
	}
	for _, r := range withoutConnectionSchema {
		assert.Contains(t, string(readToolInputSchema(true)), r.with)
	}
}

// readConnectionTarget calls dagu_read and returns its structured output
// as a client decodes it.
func readConnectionTarget(t *testing.T, ctx context.Context, svc *Service, args map[string]any) (bool, map[string]any) {
	t.Helper()
	failed, output := callReadTool(t, ctx, svc, args)
	payload, err := json.Marshal(output)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(payload, &decoded))
	return failed, decoded
}

// newConnectionReadFixture returns a service over an API that holds the
// connection work in the workspace ops, which is also a registered namespace,
// created on a Google app.
func newConnectionReadFixture(t *testing.T) (*Service, connection.Store) {
	t.Helper()
	dataDir := t.TempDir()
	cfg := &config.Config{
		Paths:              config.PathsConfig{DataDir: dataDir, WorkspacesDir: filepath.Join(dataDir, "workspaces")},
		ConnectionsEnabled: true,
	}
	_, err := namespaceregistry.New(dataDir).Create(t.Context(), namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	stores := persisfile.NewServerStores(cfg)
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	workspaces, err := stores.WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(t.Context(), workspace.NewWorkspace("ops", "")))
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	tokens, err := broker.New(broker.Config{Store: store, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	catalog, err := toolcatalog.New(toolcatalog.Config{Store: store, Locks: stores.ConnectionCatalogLocks(), Lister: toolcatalog.NewMCPLister(tokens, nil)})
	require.NoError(t, err)
	googleProvider, err := google.New(google.Config{Catalog: catalog})
	require.NoError(t, err)
	engine, err := connect.New(connect.Config{
		Store: store, Locks: stores.ConnectionLocks(), Encryptor: enc, Tokens: tokens,
		Providers: map[connection.Provider]connect.Provider{connection.ProviderGoogle: googleProvider},
	})
	require.NoError(t, err)
	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil,
		frontendapi.WithConnections(store, engine, catalog, nil), frontendapi.WithWorkspaceStore(workspaces))

	admin := auth.WithUser(context.Background(), &auth.User{
		ID: "cloud:admin", Username: "admin", Role: auth.RoleAdmin, AuthProvider: auth.AuthProviderCloud,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
	})
	created, err := api.CreateOAuthApp(admin, daguapi.CreateOAuthAppRequestObject{Body: &daguapi.CreateOAuthAppRequest{
		Name: "Google", Provider: daguapi.CreateOAuthAppRequestProviderGoogle,
		ClientId: new("client-id"), ClientSecret: new(testConnectionSecret),
		ClientType: new(daguapi.OAuthClientTypeWeb), Agent: new(true),
	}})
	require.NoError(t, err)
	ws := "ops"
	_, err = api.CreateConnection(admin, daguapi.CreateConnectionRequestObject{
		Params: daguapi.CreateConnectionParams{Workspace: &ws},
		Body: &daguapi.CreateConnectionRequest{
			Name: "work", App: new(created.(daguapi.CreateOAuthApp201JSONResponse).Id),
			Services: []daguapi.ConnectionServiceRequest{{Name: "gmail", Access: daguapi.ConnectionAccessRead}},
		},
	})
	require.NoError(t, err)
	return &Service{api: api}, store
}
