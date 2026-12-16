// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/license"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// An admin lists the GitHub accounts that Dagu Cloud holds, adds one as a
// connection of the default project, or of the global workspace while
// projects are off, and raises it to write for pushing, which drops the
// tokens of read access already cached. The listing then names the
// connection.
func TestSyncGitHubAccounts(t *testing.T) {
	t.Parallel()
	forEachSyncOwner(t, checkSyncGitHubAccounts)
}

func checkSyncGitHubAccounts(t *testing.T, projects bool, owner string) {
	a, store := newGitHubSyncAPI(t, projects)
	ctx := asSyncUser(auth.RoleAdmin)

	listed, err := a.ListSyncGitHubAccounts(ctx, apigen.ListSyncGitHubAccountsRequestObject{})
	require.NoError(t, err)
	accounts := listed.(apigen.ListSyncGitHubAccounts200JSONResponse)
	assert.True(t, accounts.CloudConnected)
	assert.Equal(t, new(a.cloud.GitHubPage()), accounts.ConsoleUrl)
	assert.True(t, strings.HasSuffix(*accounts.ConsoleUrl, "/settings/github"))
	require.Len(t, accounts.Accounts, 1, "Google accounts are not listed")
	assert.Equal(t, "Acme", accounts.Accounts[0].Login)
	assert.Nil(t, accounts.Accounts[0].Connection)

	connect := func(write bool) string {
		t.Helper()
		resp, err := a.ConnectSyncGitHubAccount(ctx, apigen.ConnectSyncGitHubAccountRequestObject{
			AccountId: "42", Body: &apigen.SyncGitHubConnectionRequest{Write: write}})
		require.NoError(t, err)
		return resp.(apigen.ConnectSyncGitHubAccount200JSONResponse).Connection
	}
	assert.Equal(t, "github-acme", connect(false))
	conn, err := store.Get(ctx, connection.Key{Workspace: owner, Name: "github-acme"})
	require.NoError(t, err)
	assert.Equal(t, connection.HolderCloud, conn.Holder)
	assert.Equal(t, "42", conn.CloudAccount)
	assert.Equal(t, connection.AccessRead, reposAccess(conn))

	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.AccessTokens = map[string]connection.AccessToken{"acme/dags": {Token: "read-token"}}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "github-acme", connect(true))
	conn, err = store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, connection.AccessWrite, reposAccess(conn))
	tokens, err := store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Empty(t, tokens.AccessTokens)
	assert.Equal(t, "github-acme", connect(false), "nothing lowers the access")

	// GitHub grants write without read, which the connection does not
	// show as a missing scope, and the connection has no grant of its own.
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.GrantedScopes = connection.TokenStatusConnected, []string{"contents:write", "metadata:read"}
		return nil
	})
	require.NoError(t, err)
	tokens, err = store.TokenState(ctx, conn)
	require.NoError(t, err)
	shown, err := json.Marshal(toConnectionResponse(conn, tokens))
	require.NoError(t, err)
	assert.Contains(t, string(shown), `"missingScopes":[]`)
	assert.NotContains(t, string(shown), `"grant"`)

	listed, err = a.ListSyncGitHubAccounts(ctx, apigen.ListSyncGitHubAccountsRequestObject{})
	require.NoError(t, err)
	assert.Equal(t, new("github-acme"), listed.(apigen.ListSyncGitHubAccounts200JSONResponse).Accounts[0].Connection)

	_, err = a.ConnectSyncGitHubAccount(ctx, apigen.ConnectSyncGitHubAccountRequestObject{
		AccountId: "7", Body: &apigen.SyncGitHubConnectionRequest{}})
	assert.Equal(t, errGitHubAccountNotFound, err)
	_, err = a.ListSyncGitHubAccounts(asSyncUser(auth.RoleManager), apigen.ListSyncGitHubAccountsRequestObject{})
	assert.Equal(t, errInsufficientPermissions, err)
}

// A git sync that authenticates with a connection names a GitHub
// connection of its owner, syncs a GitHub repository, and pushes only with
// a connection that writes.
func TestSyncConfigConnection(t *testing.T) {
	t.Parallel()
	forEachSyncOwner(t, checkSyncConfigConnection)
}

func checkSyncConfigConnection(t *testing.T, projects bool, owner string) {
	a, store := newGitHubSyncAPI(t, projects)
	ctx := asSyncUser(auth.RoleAdmin)
	_, err := store.Create(ctx, &connection.Connection{
		Workspace: owner, Name: "github-acme", Provider: connection.ProviderGitHub,
		Holder: connection.HolderCloud, CloudAccount: "42",
		Services: []connection.Service{{Name: githubReposService, Access: connection.AccessRead}},
	})
	require.NoError(t, err)

	update := func(repository, name string, push bool) error {
		_, err := a.UpdateSyncConfig(ctx, apigen.UpdateSyncConfigRequestObject{Body: &apigen.UpdateSyncConfigJSONRequestBody{
			Enabled: new(true), Repository: &repository, Branch: new("main"), PushEnabled: &push,
			Auth: &apigen.SyncAuthConfig{Type: apigen.SyncAuthConfigTypeConnection, Connection: &name},
		}})
		return err
	}
	require.NoError(t, update("https://github.com/acme/dags.git", "github-acme", false))
	for _, tt := range []struct {
		repository, connection string
		push                   bool
		want                   string
	}{
		{"https://github.com/acme/dags.git", "", false, "needs a connection"},
		{"https://gitlab.com/acme/dags.git", "github-acme", false, "https://github.com/owner/name"},
		{"https://github.com/acme/dags.git", "github-other", false, `no connection "github-other"`},
		{"https://github.com/acme/dags.git", "github-acme", true, "pushing needs write access"},
	} {
		err := update(tt.repository, tt.connection, tt.push)
		require.Error(t, err)
		assert.Contains(t, err.Error(), tt.want)
		var apiErr *Error
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	}

	// A sync that is off uses no connection, so one whose connection is
	// gone can still be turned off.
	_, err = a.UpdateSyncConfig(ctx, apigen.UpdateSyncConfigRequestObject{Body: &apigen.UpdateSyncConfigJSONRequestBody{
		Enabled: new(false), Repository: new("https://github.com/acme/dags.git"), Branch: new("main"),
		Auth: &apigen.SyncAuthConfig{Type: apigen.SyncAuthConfigTypeConnection, Connection: new("github-gone")},
	}})
	require.NoError(t, err)
}

// A change of a GitHub connection's access in its own settings drops its
// cached tokens too, as they carry the old access. Only an admin changes
// it, as Dagu Cloud grants it on the server's license.
func TestUpdateGitHubConnectionAccess(t *testing.T) {
	t.Parallel()
	a, store := newGitHubSyncAPI(t, false)
	ctx := asSyncUser(auth.RoleAdmin)
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: secret.GlobalWorkspace, Name: "github-acme", Provider: connection.ProviderGitHub,
		Holder: connection.HolderCloud, CloudAccount: "42",
		Services: []connection.Service{{Name: githubReposService, Access: connection.AccessRead}},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.AccessTokens = map[string]connection.AccessToken{"acme/dags": {Token: "read-token"}}
		return nil
	})
	require.NoError(t, err)
	write := func(ctx context.Context) error {
		_, err := a.UpdateConnection(ctx, apigen.UpdateConnectionRequestObject{Name: "github-acme", Body: &apigen.UpdateConnectionJSONRequestBody{
			Services: &[]apigen.ConnectionServiceRequest{{Name: githubReposService, Access: apigen.ConnectionAccessWrite}},
		}})
		return err
	}

	require.Error(t, write(asSyncUser(auth.RoleManager)))
	conn, err = store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, connection.AccessRead, reposAccess(conn))

	require.NoError(t, write(ctx))
	tokens, err := store.TokenState(ctx, conn)
	require.NoError(t, err)
	assert.Empty(t, tokens.AccessTokens)
}

// A GitHub account added as a connection takes a name no connection of the
// owner has, of any provider.
func TestSyncGitHubConnectionName(t *testing.T) {
	t.Parallel()
	a, store := newGitHubSyncAPI(t, false)
	ctx := asSyncUser(auth.RoleAdmin)
	_, err := store.Create(ctx, &connection.Connection{
		Workspace: secret.GlobalWorkspace, Name: "github-acme", Provider: connection.ProviderMCP,
		Grant: connection.GrantStatic, Resource: "https://mcp.example.com",
	})
	require.NoError(t, err)

	resp, err := a.ConnectSyncGitHubAccount(ctx, apigen.ConnectSyncGitHubAccountRequestObject{
		AccountId: "42", Body: &apigen.SyncGitHubConnectionRequest{}})
	require.NoError(t, err)
	assert.Equal(t, "github-acme-2", resp.(apigen.ConnectSyncGitHubAccount200JSONResponse).Connection)
}

// forEachSyncOwner runs check with projects on and off, and the owner of
// the connections of the default project's git sync.
func forEachSyncOwner(t *testing.T, check func(t *testing.T, projects bool, owner string)) {
	for _, projects := range []bool{true, false} {
		owner := secret.GlobalWorkspace
		if projects {
			owner = project.DefaultName
		}
		t.Run(fmt.Sprintf("projects=%t", projects), func(t *testing.T) {
			t.Parallel()
			check(t, projects, owner)
		})
	}
}

// newGitHubSyncAPI returns an API that serves the default project, bound to
// it while projects are on, with a connection store and a Dagu Cloud that
// holds a GitHub account, Acme with ID 42, and a Google account.
func newGitHubSyncAPI(t *testing.T, projects bool) (*API, connection.Store) {
	t.Helper()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/servers/connections/list", r.URL.Path)
		_, _ = w.Write([]byte(`[{"provider":"github","account":"Acme","account_id":"42","status":"connected"},` +
			`{"provider":"google","account":"ops@example.com","account_id":"g-1","status":"connected"}]`))
	}))
	t.Cleanup(cloud.Close)
	cfg := &config.Config{
		Paths:              config.PathsConfig{DataDir: t.TempDir()},
		ProjectsEnabled:    projects,
		ConnectionsEnabled: true,
	}
	server := persisfile.NewServerStores(cfg)
	store, err := server.ConnectionStore()
	require.NoError(t, err)
	enc, err := server.Encryptor()
	require.NoError(t, err)
	engine, err := connect.New(connect.Config{Store: store, Locks: server.ConnectionLocks(), Encryptor: enc})
	require.NoError(t, err)
	a := newSyncAPIForTest(&mockSyncService{})
	a.authService = syncAuthService{}
	a.connectionStore = store
	a.connectEngine = engine
	var opts []runtime.ManagerOption
	if projects {
		opts = append(opts, runtime.WithManagerProject(project.DefaultName))
	}
	a.dagRunMgr = runtime.NewManager(nil, nil, cfg, opts...)
	a.cloud = cloudconn.New(func() (license.CloudCredentials, bool) {
		return license.CloudCredentials{CloudURL: cloud.URL, LicenseID: "lic-1", ServerID: "srv-1", HeartbeatSecret: "secret"}, true
	})
	return a, store
}

func asSyncUser(role auth.Role) context.Context {
	return auth.WithUser(context.Background(), &auth.User{Role: role, WorkspaceAccess: auth.AllWorkspaceAccess()})
}
