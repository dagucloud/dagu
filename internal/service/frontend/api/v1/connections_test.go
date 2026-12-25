// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/generic"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/google"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/mcpauth"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	testClientSecret = "client-secret-value"
	testRefreshToken = "refresh-token-value"
	testAccessToken  = "access-token-value"
	testAccount      = "user@example.com"
)

// Every response and audit entry of the apps and connections API reports
// whether a secret is configured and never holds one, also once the
// connection holds tokens. A blank secret in a change keeps the stored one.
func TestConnectionsHideSecrets(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	assert.True(t, app.ClientSecretConfigured)
	conn := f.createConnection(t, admin, "ops", "work", app.Id)
	assert.Equal(t, apigen.ConnectionStatusPending, conn.Status)
	assert.False(t, conn.RefreshTokenConfigured)
	f.connect(t, "ops", "work")

	blank := " "
	appResp, err := f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{
		AppId: app.Id,
		Body:  &apigen.UpdateOAuthAppRequest{ClientSecret: &blank},
	})
	require.NoError(t, err)
	stored, err := f.store.GetApp(t.Context(), app.Id)
	require.NoError(t, err)
	assert.Equal(t, testClientSecret, stored.ClientSecret)

	appList, err := f.api.ListOAuthApps(admin, apigen.ListOAuthAppsRequestObject{})
	require.NoError(t, err)
	appGet, err := f.api.GetOAuthApp(admin, apigen.GetOAuthAppRequestObject{AppId: app.Id})
	require.NoError(t, err)
	connList, err := f.api.ListConnections(admin, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
	require.NoError(t, err)
	connGet, err := f.api.GetConnection(admin, apigen.GetConnectionRequestObject{Name: "work", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	readWrite := []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessWrite}}
	connPatch, err := f.api.UpdateConnection(admin, apigen.UpdateConnectionRequestObject{
		Name:   "work",
		Params: apigen.UpdateConnectionParams{Workspace: new("ops")},
		Body:   &apigen.UpdateConnectionRequest{Services: &readWrite},
	})
	require.NoError(t, err)

	got := connGet.(apigen.GetConnection200JSONResponse)
	assert.Equal(t, apigen.ConnectionStatusConnected, got.Status)
	assert.True(t, got.RefreshTokenConfigured)
	assert.Equal(t, "user@example.com", valueOf(got.Account))
	assert.Empty(t, got.Services[0].MissingScopes)
	patched := connPatch.(apigen.UpdateConnection200JSONResponse)
	assert.Equal(t, []string{
		"https://www.googleapis.com/auth/gmail.compose",
		"https://www.googleapis.com/auth/gmail.modify",
	}, patched.Services[0].MissingScopes, "a service changed later lacks its new scopes until a reconnect")
	assert.True(t, appGet.(apigen.GetOAuthApp200JSONResponse).ClientSecretConfigured)

	for _, resp := range []any{app, conn, appResp, appList, appGet, connList, connGet, connPatch, f.audit.entries} {
		payload := mustJSON(t, resp)
		for _, secret := range []string{testClientSecret, testRefreshToken, testAccessToken} {
			assert.NotContains(t, payload, secret)
		}
	}
}

// Each role can do what RFC 025's permissions list for apps and
// connections, and nothing more. A user who cannot see a workspace finds
// no connection in it.
func TestConnectionsRoles(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)
	opsRole := func(role auth.Role) context.Context {
		return asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: role}}})
	}
	viewer, developer, manager := opsRole(auth.RoleViewer), opsRole(auth.RoleDeveloper), opsRole(auth.RoleManager)
	globalDeveloper := asConnectionUser(auth.RoleDeveloper, auth.AllWorkspaceAccess())
	namespaceManager := auth.WithUser(context.Background(), &auth.User{
		ID: "cloud:namespace-manager", Username: "namespace-manager", Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: "ops-id", Role: auth.RoleManager}},
	})

	create := func(ctx context.Context, ws, name string, export bool) error {
		resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{
			Params: apigen.CreateConnectionParams{Workspace: &ws},
			Body: &apigen.CreateConnectionRequest{
				Name: name, App: &app.Id, AllowTokenExport: &export,
				Services: []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}},
			},
		})
		return expectResponse[apigen.CreateConnection201JSONResponse](resp, err)
	}
	get := func(ctx context.Context, ws string) error {
		resp, err := f.api.GetConnection(ctx, apigen.GetConnectionRequestObject{Name: "work", Params: apigen.GetConnectionParams{Workspace: &ws}})
		return expectResponse[apigen.GetConnection200JSONResponse](resp, err)
	}
	listApps := func(ctx context.Context) error {
		resp, err := f.api.ListOAuthApps(ctx, apigen.ListOAuthAppsRequestObject{})
		return expectResponse[apigen.ListOAuthApps200JSONResponse](resp, err)
	}
	createApp := func(ctx context.Context) error {
		resp, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{Body: googleAppRequest()})
		return expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err)
	}

	require.NoError(t, get(viewer, "ops"))
	requireForbidden(t, create(viewer, "ops", "viewer", false))
	requireForbidden(t, create(developer, "ops", "developer", false))
	require.NoError(t, create(manager, "ops", "manager", false))
	requireForbidden(t, create(manager, "ops", "export", true), "token export needs admin")
	require.NoError(t, create(admin, "ops", "export", true))
	requireStatus(t, http.StatusNotFound, create(manager, "billing", "other", false))
	requireStatus(t, http.StatusNotFound, get(viewerIn("billing"), "ops"))

	requireForbidden(t, createApp(manager))
	require.NoError(t, createApp(admin))
	require.NoError(t, listApps(namespaceManager), "a manager in a namespace picks an app")
	require.NoError(t, listApps(globalDeveloper), "a developer may change the notification settings")
	requireForbidden(t, listApps(viewer))

	export := false
	resp, err := f.api.UpdateConnection(manager, apigen.UpdateConnectionRequestObject{
		Name:   "export",
		Params: apigen.UpdateConnectionParams{Workspace: new("ops")},
		Body:   &apigen.UpdateConnectionRequest{AllowTokenExport: &export},
	})
	requireForbidden(t, expectResponse[apigen.UpdateConnection200JSONResponse](resp, err))
	delResp, err := f.api.DeleteConnection(viewer, apigen.DeleteConnectionRequestObject{Name: "manager", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	requireForbidden(t, expectResponse[apigen.DeleteConnection204Response](delResp, err))
	delResp, err = f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "manager", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](delResp, err))
}

// A connection whose token state is missing, as a create that stopped
// halfway leaves it, or cannot be decoded is shown as broken, not hidden, so
// it can be removed and added again.
func TestConnectionsShowBrokenTokenState(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(path string) error{
		"Missing": os.Remove,
		"Corrupt": func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newConnectionsFixture(t)
			admin := f.admin()
			app := f.createApp(t, admin)
			f.createConnection(t, admin, "ops", "work", app.Id)
			files := f.tokenFiles(t)
			require.Len(t, files, 1)
			require.NoError(t, damage(files[0]))

			resp, err := f.api.ListConnections(admin, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
			require.NoError(t, err)
			listed := resp.(apigen.ListConnections200JSONResponse).Connections
			require.Len(t, listed, 1)
			assert.Equal(t, apigen.ConnectionStatusBroken, listed[0].Status)
			assert.Contains(t, valueOf(listed[0].StatusReason), "Remove the connection")

			delResp, err := f.api.DeleteConnection(admin, apigen.DeleteConnectionRequestObject{Name: "work", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
			require.NoError(t, expectResponse[apigen.DeleteConnection204Response](delResp, err))
		})
	}
}

// Removing a connection revokes its refresh token, and the audit log
// records the removal and the revocation without the token.
func TestDeleteConnectionRevokes(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)
	f.connect(t, "ops", "work")

	resp, err := f.api.DeleteConnection(admin, apigen.DeleteConnectionRequestObject{Name: "work", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](resp, err))

	_, err = f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
	require.ErrorIs(t, err, connection.ErrNotFound)
	assert.Equal(t, []string{testRefreshToken}, f.provider.revoked)
	actions := auditActions(f.audit)
	assert.Contains(t, actions, "connection_delete")
	assert.Contains(t, actions, "connection_token_revoke")
	assert.NotContains(t, mustJSON(t, f.audit.entries), testRefreshToken)
}

// An app that a connection uses cannot be deleted, nor change the client
// type its connections were created for. The refusal names the connection
// with its workspace.
func TestOAuthAppInUse(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)
	changeType := func() error {
		resp, err := f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{
			AppId: app.Id,
			Body:  &apigen.UpdateOAuthAppRequest{ClientType: new(apigen.OAuthClientTypeDesktop)},
		})
		return expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp, err)
	}
	deleteApp := func() error {
		resp, err := f.api.DeleteOAuthApp(admin, apigen.DeleteOAuthAppRequestObject{AppId: app.Id})
		return expectResponse[apigen.DeleteOAuthApp204Response](resp, err)
	}

	for _, err := range []error{changeType(), deleteApp()} {
		requireStatus(t, http.StatusConflict, err)
		assert.ErrorContains(t, err, "ops/work")
	}

	delResp, err := f.api.DeleteConnection(admin, apigen.DeleteConnectionRequestObject{Name: "work", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](delResp, err))
	require.NoError(t, changeType())
	require.NoError(t, deleteApp())
}

// Only a new client ID or secret returns an invalid app to ok, and the
// return is recorded once.
func TestUpdateOAuthAppRestoresInvalidApp(t *testing.T) {
	t.Parallel()
	var changes []broker.StatusChange
	f := newConnectionsFixture(t, apiv1.WithConnectionStatusRecorder(func(_ context.Context, change broker.StatusChange) {
		changes = append(changes, change)
	}))
	admin := f.admin()
	app := f.createApp(t, admin)
	_, err := f.store.UpdateApp(admin, app.Id, func(a *connection.App) error {
		a.Status, a.StatusReason = connection.AppStatusInvalid, "invalid_client"
		return nil
	})
	require.NoError(t, err)
	update := func(body apigen.UpdateOAuthAppRequest) apigen.OAuthApp {
		resp, err := f.api.UpdateOAuthApp(admin, apigen.UpdateOAuthAppRequestObject{AppId: app.Id, Body: &body})
		require.NoError(t, expectResponse[apigen.UpdateOAuthApp200JSONResponse](resp, err))
		return apigen.OAuthApp(resp.(apigen.UpdateOAuthApp200JSONResponse))
	}

	renamed := update(apigen.UpdateOAuthAppRequest{Name: new("Renamed")})
	assert.Equal(t, apigen.OAuthAppStatusInvalid, renamed.Status)
	assert.Empty(t, changes)

	fixed := update(apigen.UpdateOAuthAppRequest{ClientSecret: new("GOCSPX-new")})
	assert.Equal(t, apigen.OAuthAppStatusOk, fixed.Status)
	assert.Equal(t, []broker.StatusChange{{
		App:     app.Id,
		AppFrom: connection.AppStatusInvalid,
		AppTo:   connection.AppStatusOK,
	}}, changes)
}

// A Google client JSON registers an app as downloaded. A web client must
// list the server callback that the server would register, and the file
// takes the place of the client fields.
func TestCreateOAuthAppFromClientFile(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t, apiv1.WithPublicURLResolver(func() string { return "https://dagu.example.com" }))
	create := func(file string, clientID *string) (apigen.OAuthApp, error) {
		resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: &apigen.CreateOAuthAppRequest{
			Name: "Google", Provider: apigen.CreateOAuthAppRequestProviderGoogle, ClientFile: &file, ClientId: clientID,
		}})
		if err := expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err); err != nil {
			return apigen.OAuthApp{}, err
		}
		return apigen.OAuthApp(resp.(apigen.CreateOAuthApp201JSONResponse)), nil
	}
	clientFile := func(kind, redirect string) string {
		return `{"` + kind + `": {"client_id": "client-1.apps.googleusercontent.com", "client_secret": "` + testClientSecret + `", "redirect_uris": ["` + redirect + `"]}}`
	}

	web, err := create(clientFile("web", "https://dagu.example.com/oauth/callback"), nil)
	require.NoError(t, err)
	assert.Equal(t, apigen.OAuthClientTypeWeb, *web.ClientType)
	assert.Equal(t, "client-1.apps.googleusercontent.com", *web.ClientId)
	assert.True(t, web.ClientSecretConfigured)
	assert.NotContains(t, mustJSON(t, web), testClientSecret)
	stored, err := f.store.GetApp(t.Context(), web.Id)
	require.NoError(t, err)
	assert.Equal(t, testClientSecret, stored.ClientSecret)

	desktop, err := create(clientFile("installed", "http://localhost"), nil)
	require.NoError(t, err)
	assert.Equal(t, apigen.OAuthClientTypeDesktop, *desktop.ClientType)

	_, err = create(clientFile("web", "https://other.example.com/oauth/callback"), nil)
	requireStatus(t, http.StatusBadRequest, err)
	assert.ErrorContains(t, err, "https://dagu.example.com/oauth/callback")
	_, err = create(clientFile("web", "https://dagu.example.com/oauth/callback"), new("client-2"))
	requireStatus(t, http.StatusBadRequest, err)
}

// An mcp app is refused, since no request sets what discovery finds nor the
// resource URL of an mcp connection, and so is an oauth2 app without its
// endpoints. The schema leaves mcp out, and the handler refuses it also
// without request validation.
func TestCreateOAuthAppProviders(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	for _, provider := range []apigen.ConnectionProviderName{apigen.ConnectionProviderNameOauth2, apigen.ConnectionProviderNameMcp} {
		body := googleAppRequest()
		body.Provider = apigen.CreateOAuthAppRequestProvider(provider)
		resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: body})
		requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err))
	}
}

// The API takes no provider microsoft and no service_account client type,
// and refuses each as it refuses any other unknown provider or client type.
func TestCreateOAuthAppRefusesRemovedValues(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true })
	token := getAdminToken(t, server)
	post := func(change map[string]any, status int) {
		t.Helper()
		body := map[string]any{"name": "Google", "provider": "google", "clientId": "client-id", "clientSecret": testClientSecret, "clientType": "web"}
		maps.Copy(body, change)
		server.Client().Post("/api/v1/oauth-apps", body).WithBearerToken(token).ExpectStatus(status).Send(t)
	}
	post(nil, http.StatusCreated)
	post(map[string]any{"provider": "microsoft"}, http.StatusBadRequest)
	post(map[string]any{"clientType": "service_account"}, http.StatusBadRequest)
}

// A workspace that owns connections cannot be deleted or renamed, since a
// workspace created later under its name would inherit them.
func TestWorkspaceWithConnections(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	ws, err := f.workspaces.GetByName(t.Context(), "ops")
	require.NoError(t, err)
	app := f.createApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)

	rename := "ops2"
	updResp, err := f.api.UpdateWorkspace(admin, apigen.UpdateWorkspaceRequestObject{WorkspaceId: ws.ID, Body: &apigen.UpdateWorkspaceJSONRequestBody{Name: &rename}})
	err = expectResponse[apigen.UpdateWorkspace200JSONResponse](updResp, err)
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "work")
	description := "kept"
	updResp, err = f.api.UpdateWorkspace(admin, apigen.UpdateWorkspaceRequestObject{WorkspaceId: ws.ID, Body: &apigen.UpdateWorkspaceJSONRequestBody{Description: &description}})
	require.NoError(t, expectResponse[apigen.UpdateWorkspace200JSONResponse](updResp, err))
	delResp, err := f.api.DeleteWorkspace(admin, apigen.DeleteWorkspaceRequestObject{WorkspaceId: ws.ID})
	err = expectResponse[apigen.DeleteWorkspace204Response](delResp, err)
	requireStatus(t, http.StatusConflict, err)
	assert.ErrorContains(t, err, "work")

	connResp, err := f.api.DeleteConnection(admin, apigen.DeleteConnectionRequestObject{Name: "work", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](connResp, err))
	delResp, err = f.api.DeleteWorkspace(admin, apigen.DeleteWorkspaceRequestObject{WorkspaceId: ws.ID})
	require.NoError(t, expectResponse[apigen.DeleteWorkspace204Response](delResp, err))
}

// While connections are off, the API has no connection store, yet a
// workspace that owns connections an earlier run stored still cannot be
// deleted or renamed. Without stored connections, deleting a workspace
// creates no connection directory.
func TestWorkspaceWithStoredConnections(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	f.createConnection(t, admin, "ops", "work", app.Id)

	off := func(dataDir string) (*apiv1.API, workspace.Store) {
		cfg := &config.Config{Paths: config.PathsConfig{DataDir: dataDir, WorkspacesDir: filepath.Join(dataDir, "workspaces")}}
		stores := persisfile.NewServerStores(cfg)
		workspaces, err := stores.WorkspaceStore()
		require.NoError(t, err)
		return apiv1.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil,
			apiv1.WithWorkspaceStore(workspaces),
			apiv1.WithStoredConnections(stores.StoredConnectionStore),
		), workspaces
	}

	stored, _ := off(f.dataDir)
	ws, err := f.workspaces.GetByName(t.Context(), "ops")
	require.NoError(t, err)
	rename := "ops2"
	updResp, err := stored.UpdateWorkspace(admin, apigen.UpdateWorkspaceRequestObject{WorkspaceId: ws.ID, Body: &apigen.UpdateWorkspaceJSONRequestBody{Name: &rename}})
	requireStatus(t, http.StatusConflict, expectResponse[apigen.UpdateWorkspace200JSONResponse](updResp, err))
	delResp, err := stored.DeleteWorkspace(admin, apigen.DeleteWorkspaceRequestObject{WorkspaceId: ws.ID})
	requireStatus(t, http.StatusConflict, expectResponse[apigen.DeleteWorkspace204Response](delResp, err))

	dataDir := t.TempDir()
	fresh, workspaces := off(dataDir)
	require.NoError(t, workspaces.Create(t.Context(), workspace.NewWorkspace("dev", "")))
	dev, err := workspaces.GetByName(t.Context(), "dev")
	require.NoError(t, err)
	delResp, err = fresh.DeleteWorkspace(admin, apigen.DeleteWorkspaceRequestObject{WorkspaceId: dev.ID})
	require.NoError(t, expectResponse[apigen.DeleteWorkspace204Response](delResp, err))
	assert.NoDirExists(t, filepath.Join(dataDir, "connections"))
}

// A connection request is refused when no run could use the connection or
// the store would hold a host it must not: a workspace name with uppercase
// letters, a workspace that does not exist and whose later namesake would
// inherit it, a service the provider lacks, or a bound host with a scheme.
func TestCreateConnectionValidation(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	create := func(ws *string, service string, hosts []string) error {
		resp, err := f.api.CreateConnection(admin, apigen.CreateConnectionRequestObject{
			Params: apigen.CreateConnectionParams{Workspace: ws},
			Body: &apigen.CreateConnectionRequest{
				Name: "work", App: &app.Id, BoundHosts: &hosts,
				Services: []apigen.ConnectionServiceRequest{{Name: service, Access: apigen.ConnectionAccessRead}},
			},
		})
		return expectResponse[apigen.CreateConnection201JSONResponse](resp, err)
	}

	requireStatus(t, http.StatusBadRequest, create(new("Ops"), "gmail", nil))
	requireStatus(t, http.StatusBadRequest, create(new("default"), "gmail", nil))
	requireStatus(t, http.StatusNotFound, create(new("gone"), "gmail", nil))
	requireStatus(t, http.StatusBadRequest, create(new("ops"), "tasks", nil))
	requireStatus(t, http.StatusBadRequest, create(new("ops"), "gmail", []string{"https://api.example.com"}))
	requireStatus(t, http.StatusBadRequest, create(new("ops"), "gmail", []string{"*.example.com"}))
	require.NoError(t, create(new("ops"), "gmail", []string{"api.example.com:8443"}))

	resp, err := f.api.GetConnection(admin, apigen.GetConnectionRequestObject{Name: "work", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, "ops", resp.(apigen.GetConnection200JSONResponse).Workspace)
	requireStatus(t, http.StatusConflict, create(new("ops"), "gmail", nil))
}

type connectionsFixture struct {
	api *apiv1.API
	cfg *config.Config
	// store is under the one that the API, the engine, and the broker
	// write through, so a write to it reports no change, as a write of
	// another process does not.
	store      connection.Store
	workspaces workspace.Store
	provider   *fakeGoogle
	tokens     *failingTokens
	audit      *recordingAuditStore
	dataDir    string
	// states is the connect engine's store.
	states *failingStates
	// changes counts the status changes and removals that the API, the
	// engine, and the broker made.
	changes atomic.Int32
}

func newConnectionsFixture(t *testing.T, opts ...apiv1.APIOption) *connectionsFixture {
	t.Helper()
	return newConnectionsFixtureWith(t, false, opts...)
}

// newConnectionsFixtureWith is newConnectionsFixture whose API, with
// readsModels, reads the model catalogs of model connections from their
// providers. Only a test whose providers are local servers asks for it,
// since a create or a key change starts a read in the background.
func newConnectionsFixtureWith(t *testing.T, readsModels bool, opts ...apiv1.APIOption) *connectionsFixture {
	t.Helper()
	dataDir := t.TempDir()
	cfg := &config.Config{
		Paths: config.PathsConfig{DataDir: dataDir, WorkspacesDir: filepath.Join(dataDir, "workspaces")},
		// The handlers run as they do behind experimental_connections.
		ConnectionsEnabled: true,
	}
	registerNamespace(t, dataDir, "ops")
	stores := persisfile.NewServerStores(cfg)
	store, err := stores.ConnectionStore()
	require.NoError(t, err)
	workspaces, err := stores.WorkspaceStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)

	// As in the server, each change reported reads the connections again
	// at the next count.
	var f *connectionsFixture
	watched := connection.WatchStatus(store, func() {
		f.changes.Add(1)
		f.api.ConnectionsChanged()
	})
	tokens, err := broker.New(broker.Config{Store: watched, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	static := toolcatalog.NewStaticMCPLister(tokens, mcpprobe.New(httptestRoots()))
	catalog, err := toolcatalog.New(toolcatalog.Config{
		Store: watched, Locks: stores.ConnectionCatalogLocks(), Lister: toolcatalog.NewMCPLister(tokens, nil),
		Static: static, ConnectionLocks: stores.ConnectionLocks(),
	})
	require.NoError(t, err)
	googleProvider, err := google.New(google.Config{Catalog: catalog})
	require.NoError(t, err)

	f = &connectionsFixture{
		cfg: cfg, store: store, workspaces: workspaces, provider: &fakeGoogle{Provider: googleProvider},
		tokens: &failingTokens{Source: tokens}, audit: &recordingAuditStore{}, dataDir: dataDir,
		states: &failingStates{Store: watched},
	}
	engine, err := connect.New(connect.Config{
		Store:     f.states,
		Locks:     stores.ConnectionLocks(),
		Encryptor: enc,
		Tokens:    f.tokens,
		Providers: map[connection.Provider]connect.Provider{
			connection.ProviderGoogle: f.provider,
			connection.ProviderOAuth2: generic.New(),
			connection.ProviderMCP:    mcpauth.New(),
		},
		OnRevoke:    func(ctx context.Context, r connect.Revocation) { f.api.AuditRevocation(ctx, r) },
		StaticProbe: mcpprobe.New(httptestRoots()),
	})
	require.NoError(t, err)
	opts = append([]apiv1.APIOption{
		apiv1.WithConnections(watched, engine, catalog, static),
		apiv1.WithWorkspaceStore(workspaces),
		apiv1.WithAuditService(audit.New(f.audit)),
	}, opts...)
	if readsModels {
		models, err := aigateway.NewModelsReader(tokens)
		require.NoError(t, err)
		modelCatalog, err := modelcatalog.New(modelcatalog.Config{
			Store: watched, Locks: stores.ConnectionLocks(), CatalogLocks: stores.ConnectionCatalogLocks(), Fetcher: models,
			RefreshAge: 24 * time.Hour, ReadTimeout: 30 * time.Second,
		})
		require.NoError(t, err)
		opts = append(opts, apiv1.WithModelCatalog(modelCatalog))
	}
	f.api = apiv1.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil, opts...)
	require.NoError(t, workspaces.Create(t.Context(), workspace.NewWorkspace("ops", "")))
	return f
}

// registerNamespace registers the namespace name in dataDir, so the connection
// store holds connections whose owner is name.
func registerNamespace(t *testing.T, dataDir, name string) {
	t.Helper()
	_, err := namespaceregistry.New(dataDir).Create(t.Context(), namespace.CreateInput{Name: name})
	require.NoError(t, err)
}

func (f *connectionsFixture) admin() context.Context {
	return asConnectionUser(auth.RoleAdmin, auth.AllWorkspaceAccess())
}

func (f *connectionsFixture) createApp(t *testing.T, ctx context.Context) apigen.OAuthApp {
	t.Helper()
	resp, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{Body: googleAppRequest()})
	require.NoError(t, err)
	return apigen.OAuthApp(resp.(apigen.CreateOAuthApp201JSONResponse))
}

func (f *connectionsFixture) createConnection(t *testing.T, ctx context.Context, ws, name, app string) apigen.Connection {
	t.Helper()
	resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: &ws},
		Body: &apigen.CreateConnectionRequest{
			Name: name, App: &app,
			Services: []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}},
		},
	})
	require.NoError(t, err)
	return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse))
}

// connect gives the connection the tokens a confirmed consent leaves.
func (f *connectionsFixture) connect(t *testing.T, ws, name string) {
	t.Helper()
	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: ws, Name: name})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Tokens = connection.Tokens{
			Account:       "user@example.com",
			AccountID:     "sub-1",
			RefreshToken:  testRefreshToken,
			AccessTokens:  map[string]connection.AccessToken{"": {Token: testAccessToken}},
			GrantedScopes: conn.RequestedScopes(),
		}
		return nil
	})
	require.NoError(t, err)
}

// tokenFiles returns the token state files of the connections of namespace
// ops.
func (f *connectionsFixture) tokenFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(filepath.Join(f.dataDir, "namespaces", "ops", "settings", "connection-tokens"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".json") {
			files = append(files, path)
		}
		return err
	})
	require.NoError(t, err)
	return files
}

func googleAppRequest() *apigen.CreateOAuthAppRequest {
	return &apigen.CreateOAuthAppRequest{
		Name:         "Google",
		Provider:     apigen.CreateOAuthAppRequestProviderGoogle,
		ClientId:     new("client-id"),
		ClientSecret: new(testClientSecret),
		ClientType:   new(apigen.OAuthClientTypeWeb),
		Agent:        new(true),
	}
}

func asConnectionUser(role auth.Role, access *auth.WorkspaceAccess) context.Context {
	return auth.WithUser(context.Background(), &auth.User{
		ID: "cloud:" + string(role), Username: string(role), Role: role,
		WorkspaceAccess: access, AuthProvider: auth.AuthProviderCloud,
	})
}

func viewerIn(ws string) context.Context {
	return asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: ws, Role: auth.RoleViewer}}})
}

func requireStatus(t *testing.T, status int, err error) {
	t.Helper()
	var apiErr *apiv1.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, status, apiErr.HTTPStatus)
}

// failingTokens is the broker, whose Token fails with err once it is set.
type failingTokens struct {
	broker.Source
	err error
}

func (s *failingTokens) Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error) {
	if s.err != nil {
		return "", 0, s.err
	}
	return s.Source.Token(ctx, conn, resource, minTTL)
}

// failingStates is the connection store, whose next token state write
// fails with err once it is set.
type failingStates struct {
	connection.Store
	// mu guards err, which a server handler may set.
	mu  sync.Mutex
	err error
}

func (s *failingStates) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *failingStates) UpdateTokenState(ctx context.Context, conn *connection.Connection, fn func(*connection.TokenState) error) (*connection.TokenState, error) {
	s.mu.Lock()
	err := s.err
	s.err = nil
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.Store.UpdateTokenState(ctx, conn, fn)
}

// fakeGoogle is the Google provider with a consent, an identity, probes,
// and a revocation that never call Google. Each consent returns a new
// refresh token, and each probe and revocation is recorded.
type fakeGoogle struct {
	*google.Provider
	revoked  []string
	consents int
	// probed holds the access token of each probe.
	probed []string
}

func (p *fakeGoogle) RevokeScope() connect.RevokeScope { return connect.RevokesToken }

func (p *fakeGoogle) Revoke(_ context.Context, _ *connection.App, refreshToken string) error {
	p.revoked = append(p.revoked, refreshToken)
	return nil
}

func (p *fakeGoogle) Exchange(_ context.Context, cfg *oauth2.Config, _ *connection.Connection, _ string, _ ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	p.consents++
	token := &oauth2.Token{
		AccessToken:  testAccessToken,
		RefreshToken: fmt.Sprintf("%s-%d", testRefreshToken, p.consents),
		Expiry:       time.Now().Add(time.Hour),
	}
	return token.WithExtra(map[string]any{"scope": strings.Join(cfg.Scopes, " ")}), nil
}

func (p *fakeGoogle) Identity(context.Context, *connection.App, *oauth2.Token) (connect.Identity, error) {
	return connect.Identity{Account: testAccount, AccountID: "sub-1", VouchedEmail: testAccount}, nil
}

func (p *fakeGoogle) Probe(_ context.Context, _ *connection.App, conn *connection.Connection, token *oauth2.Token) []connection.Probe {
	p.probed = append(p.probed, token.AccessToken)
	probes := make([]connection.Probe, len(conn.Services))
	for i, svc := range conn.Services {
		probes[i] = connection.Probe{Service: svc.Name}
	}
	return probes
}

func auditActions(store *recordingAuditStore) []string {
	var actions []string
	for _, entry := range store.entries {
		actions = append(actions, entry.Action)
	}
	return actions
}

// The attention count covers only the workspaces the caller can see, and
// only the connections that need reconnecting; the signed-in counts leave
// out a pending connection. A removal and a reported status change each
// read the connections again.
func TestConnectionAttention(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	admin := f.admin()
	registerNamespace(t, f.dataDir, "dev")
	require.NoError(t, f.workspaces.Create(t.Context(), workspace.NewWorkspace("dev", "")))
	app := f.createApp(t, admin)
	for _, c := range []struct{ ws, name string }{{"ops", "work"}, {"ops", "fine"}, {"dev", "other"}} {
		f.createConnection(t, admin, c.ws, c.name, app.Id)
		f.connect(t, c.ws, c.name)
	}
	f.createConnection(t, admin, "dev", "pending", app.Id)
	// An identity connection signs in no account, so it is not counted.
	_, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "dev", Name: "vendor-api", Provider: connection.ProviderOIDC, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"},
	})
	require.NoError(t, err)
	setStatus := func(ws, name string, status connection.TokenStatus) {
		conn, err := f.store.Get(t.Context(), connection.Key{Workspace: ws, Name: name})
		require.NoError(t, err)
		_, err = f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
			st.Status = status
			return nil
		})
		require.NoError(t, err)
	}
	setStatus("ops", "work", connection.TokenStatusNeedsReconnect)
	setStatus("dev", "other", connection.TokenStatusNeedsReconnect)
	attention := func(ctx context.Context) apigen.ConnectionAttention {
		resp, err := f.api.GetConnectionAttention(ctx, apigen.GetConnectionAttentionRequestObject{})
		require.NoError(t, err)
		return apigen.ConnectionAttention(resp.(apigen.GetConnectionAttention200JSONResponse))
	}

	signedIn := func(counts ...apigen.ConnectionWorkspaceCount) *[]apigen.ConnectionWorkspaceCount {
		return &counts
	}
	assert.Equal(t, apigen.ConnectionAttention{
		NeedsReconnect: 2, Workspaces: []string{"dev", "ops"},
		SignedIn: signedIn(apigen.ConnectionWorkspaceCount{Workspace: "dev", Count: 1}, apigen.ConnectionWorkspaceCount{Workspace: "ops", Count: 2}),
	}, attention(admin))
	assert.Equal(t, apigen.ConnectionAttention{
		NeedsReconnect: 1, Workspaces: []string{"ops"},
		SignedIn: signedIn(apigen.ConnectionWorkspaceCount{Workspace: "ops", Count: 2}),
	}, attention(viewerIn("ops")))

	delResp, err := f.api.DeleteConnection(admin, apigen.DeleteConnectionRequestObject{Name: "work", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](delResp, err))
	assert.Equal(t, int32(1), f.changes.Load())
	assert.Equal(t, apigen.ConnectionAttention{
		NeedsReconnect: 1, Workspaces: []string{"dev"},
		SignedIn: signedIn(apigen.ConnectionWorkspaceCount{Workspace: "dev", Count: 1}, apigen.ConnectionWorkspaceCount{Workspace: "ops", Count: 1}),
	}, attention(admin))

	setStatus("dev", "other", connection.TokenStatusConnected)
	f.api.ConnectionsChanged()
	assert.Equal(t, apigen.ConnectionAttention{
		Workspaces: []string{},
		SignedIn:   signedIn(apigen.ConnectionWorkspaceCount{Workspace: "dev", Count: 1}, apigen.ConnectionWorkspaceCount{Workspace: "ops", Count: 1}),
	}, attention(admin))
}

// A list with page or perPage returns that page in name order and its
// pagination; a list without either returns every connection.
func TestListConnectionsPages(t *testing.T) {
	f := newConnectionsFixture(t)
	admin := f.admin()
	app := f.createApp(t, admin)
	for _, name := range []string{"c", "a", "b"} {
		f.createConnection(t, admin, "ops", name, app.Id)
	}
	list := func(page, perPage *int) apigen.ListConnections200JSONResponse {
		t.Helper()
		resp, err := f.api.ListConnections(viewerIn("ops"), apigen.ListConnectionsRequestObject{
			Params: apigen.ListConnectionsParams{Workspace: new("ops"), Page: page, PerPage: perPage},
		})
		require.NoError(t, err)
		return resp.(apigen.ListConnections200JSONResponse)
	}
	names := func(resp apigen.ListConnections200JSONResponse) []string {
		var out []string
		for _, conn := range resp.Connections {
			out = append(out, conn.Name)
		}
		return out
	}

	all := list(nil, nil)
	assert.Equal(t, []string{"a", "b", "c"}, names(all))
	assert.Nil(t, all.Pagination)

	paged := list(new(2), new(2))
	assert.Equal(t, []string{"c"}, names(paged))
	require.NotNil(t, paged.Pagination)
	assert.Equal(t, 3, paged.Pagination.TotalRecords)
	assert.Equal(t, 2, paged.Pagination.CurrentPage)
}

// A connected connection counts from two days before its reported refresh
// token expiry, the boundary included, and after the expiry too. A
// connection in needs_reconnect counts once, as needing a reconnect. The
// workspaces with such a connection come first. An expiry counts by the time
// of each request, so a later request counts one that crossed the mark
// without another read.
func TestConnectionAttentionExpiry(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	now := start
	f := newConnectionsFixture(t, apiv1.WithConnectionAttentionClockForTest(func() time.Time { return now }))
	admin := f.admin()
	registerNamespace(t, f.dataDir, "dev")
	require.NoError(t, f.workspaces.Create(t.Context(), workspace.NewWorkspace("dev", "")))
	app := f.createApp(t, admin)
	for _, c := range []struct {
		ws, name string
		status   connection.TokenStatus
		expiry   time.Duration
	}{
		{"dev", "boundary", connection.TokenStatusConnected, 48 * time.Hour},
		{"dev", "later", connection.TokenStatusConnected, 48*time.Hour + time.Second},
		{"dev", "ended", connection.TokenStatusConnected, -time.Hour},
		{"ops", "broken", connection.TokenStatusNeedsReconnect, time.Hour},
	} {
		f.createConnection(t, admin, c.ws, c.name, app.Id)
		f.connect(t, c.ws, c.name)
		conn, err := f.store.Get(t.Context(), connection.Key{Workspace: c.ws, Name: c.name})
		require.NoError(t, err)
		_, err = f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
			st.Status = c.status
			st.RefreshTokenExpiresAt = start.Add(c.expiry)
			return nil
		})
		require.NoError(t, err)
	}

	attention := func() apigen.ConnectionAttention {
		resp, err := f.api.GetConnectionAttention(admin, apigen.GetConnectionAttentionRequestObject{})
		require.NoError(t, err)
		return apigen.ConnectionAttention(resp.(apigen.GetConnectionAttention200JSONResponse))
	}
	signedIn := []apigen.ConnectionWorkspaceCount{{Workspace: "dev", Count: 3}, {Workspace: "ops", Count: 1}}
	assert.Equal(t, apigen.ConnectionAttention{
		NeedsReconnect:       1,
		RefreshTokenExpiring: 2,
		Workspaces:           []string{"ops", "dev"},
		SignedIn:             &signedIn,
	}, attention())

	now = start.Add(time.Second)
	assert.Equal(t, apigen.ConnectionAttention{
		NeedsReconnect:       1,
		RefreshTokenExpiring: 3,
		Workspaces:           []string{"ops", "dev"},
		SignedIn:             &signedIn,
	}, attention())
}

// Each connection endpoint admits the lowest role that RFC 025's
// permissions list for it, and every role above, and refuses the roles
// below with 403. A call names what does not exist or sends what is not
// valid, so an admitted call fails past the check and changes little.
// Roles here hold every workspace; TestConnectionsRoles covers grants in
// one workspace.
func TestConnectionEndpointRoles(t *testing.T) {
	t.Parallel()
	ops := new("ops")
	const missing = "missing"
	type roleCase struct {
		name string
		// min is the lowest role admitted.
		min  auth.Role
		call func(f *connectionsFixture, ctx context.Context) error
	}
	tests := []roleCase{
		{"ListOAuthApps", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListOAuthApps(ctx, apigen.ListOAuthAppsRequestObject{})
			return err
		}},
		{"GetOAuthApp", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetOAuthApp(ctx, apigen.GetOAuthAppRequestObject{AppId: missing})
			return err
		}},
		{"CreateOAuthApp", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateOAuthApp(ctx, apigen.CreateOAuthAppRequestObject{})
			return err
		}},
		{"UpdateOAuthApp", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.UpdateOAuthApp(ctx, apigen.UpdateOAuthAppRequestObject{AppId: missing})
			return err
		}},
		{"DeleteOAuthApp", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.DeleteOAuthApp(ctx, apigen.DeleteOAuthAppRequestObject{AppId: missing})
			return err
		}},
		{"ShareOAuthApp", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ShareOAuthApp(ctx, apigen.ShareOAuthAppRequestObject{AppId: missing, Body: &apigen.ShareOAuthAppRequest{All: new(true)}})
			return err
		}},
		{"ListOAuthAppShares", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListOAuthAppShares(ctx, apigen.ListOAuthAppSharesRequestObject{AppId: missing})
			return err
		}},
		{"ListConnections", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListConnections(ctx, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: ops}})
			return err
		}},
		{"GetConnection", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetConnection(ctx, apigen.GetConnectionRequestObject{Name: missing, Params: apigen.GetConnectionParams{Workspace: ops}})
			return err
		}},
		{"CreateConnection", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: ops}})
			return err
		}},
		{"CreateConnection/TokenExport", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{
				Params: apigen.CreateConnectionParams{Workspace: ops},
				Body:   &apigen.CreateConnectionRequest{Name: "export", App: new(missing), AllowTokenExport: new(true)},
			})
			return err
		}},
		{"CreateConnection/ClientCredentials", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{
				Params: apigen.CreateConnectionParams{Workspace: ops},
				Body: &apigen.CreateConnectionRequest{
					Name: "client", App: new(missing), Grant: new(apigen.CreateConnectionRequestGrantClientCredentials),
				},
			})
			return err
		}},
		{"UpdateConnection", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{Name: "work", Params: apigen.UpdateConnectionParams{Workspace: ops}})
			return err
		}},
		{"UpdateConnection/TokenExport", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{
				Name: "work", Params: apigen.UpdateConnectionParams{Workspace: ops},
				Body: &apigen.UpdateConnectionRequest{AllowTokenExport: new(true)},
			})
			return err
		}},
		{"UpdateConnection/ClientCredentialsScopes", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{
				Name: "robot", Params: apigen.UpdateConnectionParams{Workspace: ops},
				Body: &apigen.UpdateConnectionRequest{Scopes: &[]string{"write"}},
			})
			return err
		}},
		{"UpdateConnection/ClientCredentialsBoundHosts", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{
				Name: "robot", Params: apigen.UpdateConnectionParams{Workspace: ops},
				Body: &apigen.UpdateConnectionRequest{BoundHosts: &[]string{"api2.example.com"}},
			})
			return err
		}},
		{"DeleteConnection", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.DeleteConnection(ctx, apigen.DeleteConnectionRequestObject{Name: missing, Params: apigen.DeleteConnectionParams{Workspace: ops}})
			return err
		}},
		{"StartConnectionAuthorization", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.StartConnectionAuthorization(ctx, apigen.StartConnectionAuthorizationRequestObject{
				Name: missing, Params: apigen.StartConnectionAuthorizationParams{Workspace: ops},
			})
			return err
		}},
		{"StartConnectionAuthorization/DeviceCode", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.StartConnectionAuthorization(ctx, apigen.StartConnectionAuthorizationRequestObject{
				Name: missing, Params: apigen.StartConnectionAuthorizationParams{Workspace: ops},
				Body: &apigen.StartConnectionAuthorizationRequest{Mode: new(apigen.ConnectionRedirectModeDeviceCode)},
			})
			return err
		}},
		{"GetConnectionAuthorization", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetConnectionAuthorization(ctx, apigen.GetConnectionAuthorizationRequestObject{
				Name: "work", Params: apigen.GetConnectionAuthorizationParams{Workspace: ops, Session: missing},
			})
			return err
		}},
		{"CompleteConnectionAuthorization", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CompleteConnectionAuthorization(ctx, apigen.CompleteConnectionAuthorizationRequestObject{
				Name: missing, Params: apigen.CompleteConnectionAuthorizationParams{Workspace: ops},
			})
			return err
		}},
		{"ConfirmConnectionAuthorization", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ConfirmConnectionAuthorization(ctx, apigen.ConfirmConnectionAuthorizationRequestObject{
				Name: missing, Params: apigen.ConfirmConnectionAuthorizationParams{Workspace: ops},
			})
			return err
		}},
		{"CancelConnectionAuthorization", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CancelConnectionAuthorization(ctx, apigen.CancelConnectionAuthorizationRequestObject{
				Name: missing, Params: apigen.CancelConnectionAuthorizationParams{Workspace: ops},
			})
			return err
		}},
		{"FetchConnectionToken", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.FetchConnectionToken(ctx, apigen.FetchConnectionTokenRequestObject{Name: missing, Params: apigen.FetchConnectionTokenParams{Workspace: ops}})
			return err
		}},
		{"ImportConnection", auth.RoleManager, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ImportConnection(ctx, apigen.ImportConnectionRequestObject{Name: "imported", Params: apigen.ImportConnectionParams{Workspace: ops}})
			return err
		}},
		{"TestConnection", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.TestConnection(ctx, apigen.TestConnectionRequestObject{Name: missing, Params: apigen.TestConnectionParams{Workspace: ops}})
			return err
		}},
		{"ListConnectionTools", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListConnectionTools(ctx, apigen.ListConnectionToolsRequestObject{Name: missing, Params: apigen.ListConnectionToolsParams{Workspace: ops}})
			return err
		}},
		{"GetConnectionModels", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetConnectionModels(ctx, apigen.GetConnectionModelsRequestObject{Name: missing, Params: apigen.GetConnectionModelsParams{Workspace: ops}})
			return err
		}},
		{"ReloadConnectionModels", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ReloadConnectionModels(ctx, apigen.ReloadConnectionModelsRequestObject{Name: missing, Params: apigen.ReloadConnectionModelsParams{Workspace: ops}})
			return err
		}},
		{"CallConnectionTool", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CallConnectionTool(ctx, apigen.CallConnectionToolRequestObject{
				Name: missing, Tool: "whoami", Params: apigen.CallConnectionToolParams{Workspace: ops},
			})
			return err
		}},
		{"AnswerConnectionToolCall", auth.RoleDeveloper, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.AnswerConnectionToolCall(ctx, apigen.AnswerConnectionToolCallRequestObject{
				Name: missing, Call: missing, Params: apigen.AnswerConnectionToolCallParams{Workspace: ops},
			})
			return err
		}},
		{"GetConnectionAttention", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetConnectionAttention(ctx, apigen.GetConnectionAttentionRequestObject{})
			return err
		}},
		{"ListConnectionProviders", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListConnectionProviders(ctx, apigen.ListConnectionProvidersRequestObject{})
			return err
		}},
		{"ListConnectionTemplates", auth.RoleViewer, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ListConnectionTemplates(ctx, apigen.ListConnectionTemplatesRequestObject{})
			return err
		}},
		{"GetNotificationConnection", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetNotificationConnection(ctx, apigen.GetNotificationConnectionRequestObject{})
			return err
		}},
		{"CreateNotificationConnection", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateNotificationConnection(ctx, apigen.CreateNotificationConnectionRequestObject{})
			return err
		}},
		{"CreateNotificationConnection/ClientCredentials", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CreateNotificationConnection(ctx, apigen.CreateNotificationConnectionRequestObject{
				Body: &apigen.CreateNotificationConnectionRequest{App: missing, Grant: new(apigen.CreateNotificationConnectionRequestGrantClientCredentials)},
			})
			return err
		}},
		{"DeleteNotificationConnection", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.DeleteNotificationConnection(ctx, apigen.DeleteNotificationConnectionRequestObject{})
			return err
		}},
		{"StartNotificationConnectionAuthorization", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.StartNotificationConnectionAuthorization(ctx, apigen.StartNotificationConnectionAuthorizationRequestObject{
				Body: &apigen.StartConnectionAuthorizationRequest{Mode: new(apigen.ConnectionRedirectMode(""))},
			})
			return err
		}},
		{"GetNotificationConnectionAuthorization", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.GetNotificationConnectionAuthorization(ctx, apigen.GetNotificationConnectionAuthorizationRequestObject{
				Params: apigen.GetNotificationConnectionAuthorizationParams{Session: missing},
			})
			return err
		}},
		{"CompleteNotificationConnectionAuthorization", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CompleteNotificationConnectionAuthorization(ctx, apigen.CompleteNotificationConnectionAuthorizationRequestObject{})
			return err
		}},
		{"ConfirmNotificationConnectionAuthorization", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.ConfirmNotificationConnectionAuthorization(ctx, apigen.ConfirmNotificationConnectionAuthorizationRequestObject{})
			return err
		}},
		{"CancelNotificationConnectionAuthorization", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.CancelNotificationConnectionAuthorization(ctx, apigen.CancelNotificationConnectionAuthorizationRequestObject{
				Params: apigen.CancelNotificationConnectionAuthorizationParams{Session: missing},
			})
			return err
		}},
		{"FetchNotificationConnectionToken", auth.RoleAdmin, func(f *connectionsFixture, ctx context.Context) error {
			_, err := f.api.FetchNotificationConnectionToken(ctx, apigen.FetchNotificationConnectionTokenRequestObject{})
			return err
		}},
	}
	// Every connection operation of the OpenAPI document has a row, so one
	// added later cannot go unchecked.
	spec, err := apigen.GetSpec()
	require.NoError(t, err)
	for path, item := range spec.Paths.Map() {
		if !slices.ContainsFunc([]string{"/connections", "/connection-", "/oauth-apps", "/notification-settings/connection"},
			func(prefix string) bool { return strings.HasPrefix(path, prefix) }) {
			continue
		}
		for _, op := range item.Operations() {
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			assert.True(t, slices.ContainsFunc(tests, func(tt roleCase) bool { return tt.name == name }), "no row for %s", name)
		}
	}

	roles := []auth.Role{auth.RoleViewer, auth.RoleOperator, auth.RoleDeveloper, auth.RoleManager, auth.RoleAdmin}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newRolesFixture(t)
			admitted := false
			for _, role := range roles {
				admitted = admitted || role == tt.min
				err := tt.call(f, asConnectionUser(role, auth.AllWorkspaceAccess()))
				var apiErr *apiv1.Error
				forbidden := errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusForbidden
				assert.Equal(t, !admitted, forbidden, "%s: %v", role, err)
			}
		})
	}
}

// newRolesFixture returns a fixture whose workspace ops holds work, an
// authorization code connection, and robot, a client_credentials one whose
// token endpoint is local, and whose notification connection waits to
// connect.
func newRolesFixture(t *testing.T) *connectionsFixture {
	t.Helper()
	f := newConnectionsFixture(t, apiv1.WithNotificationService(notificationservice.New(nil, nil)))
	admin := f.admin()
	f.createConnection(t, admin, "ops", "work", f.createApp(t, admin).Id)
	server := oauth2test.New(t, oauth2test.Options{ClientID: "client-id", ClientSecret: testClientSecret, ExpiresIn: 3600})
	app := f.createOAuth2App(t, endpoints(server.URL), testClientSecret)
	_, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "robot", Provider: connection.ProviderOAuth2, App: app.Id,
		Grant: connection.GrantClientCredentials, Scopes: []string{"read"}, BoundHosts: []string{"api.example.com"},
	})
	require.NoError(t, err)
	resp, err := f.api.CreateNotificationConnection(admin, apigen.CreateNotificationConnectionRequestObject{
		Body: &apigen.CreateNotificationConnectionRequest{App: app.Id, Scopes: []string{"mail"}, BoundHosts: []string{"smtp.example.com"}},
	})
	require.NoError(t, expectResponse[apigen.CreateNotificationConnection201JSONResponse](resp, err))
	return f
}
