// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespacerecord"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func listNamespaces(t *testing.T, server test.Server, token string) api.NamespaceListResponse {
	t.Helper()
	resp := server.Client().Get("/api/v1/namespaces").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).
		Send(t)
	var result api.NamespaceListResponse
	resp.Unmarshal(t, &result)
	return result
}

func namespaceNames(list api.NamespaceListResponse) []string {
	names := make([]string, 0, len(list.Namespaces))
	for _, p := range list.Namespaces {
		names = append(names, p.Name)
	}
	return names
}

// TestNamespaces proves Spec 102 "Lifecycle" over the API: an admin creates
// a namespace, changes its display name, and deletes it, and every caller
// lists only the namespaces it has a role in.
func TestNamespaces(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	_, err := namespaceregistry.New(server.Config.Paths.DataDir).EnsureDefault(context.Background())
	require.NoError(t, err)
	adminToken := getAdminToken(t, server)

	resp := server.Client().Post("/api/v1/namespaces", api.CreateNamespaceRequest{Name: "ops", DisplayName: new("Operations")}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)
	var created api.Namespace
	resp.Unmarshal(t, &created)
	assert.Equal(t, "ops", created.Name)
	assert.Equal(t, "Operations", created.DisplayName)
	assert.Equal(t, api.NamespaceStateActive, created.State)
	assert.Equal(t, api.UserRoleAdmin, created.Role)
	assert.DirExists(t, filepath.Join(server.Config.Paths.NamespacesDir, "ops"))

	for _, tc := range []struct {
		name   string
		status int
	}{{"OPS", http.StatusConflict}, {"-ops", http.StatusBadRequest}, {"default", http.StatusBadRequest}} {
		server.Client().Post("/api/v1/namespaces", api.CreateNamespaceRequest{Name: tc.name}).
			WithBearerToken(adminToken).
			ExpectStatus(tc.status).
			Send(t)
	}

	server.Client().Patch("/api/v1/namespaces/ops", api.UpdateNamespaceRequest{}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusBadRequest).
		Send(t)
	resp = server.Client().Patch("/api/v1/namespaces/OPS", api.UpdateNamespaceRequest{DisplayName: new("Ops team")}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.Namespace
	resp.Unmarshal(t, &updated)
	assert.Equal(t, "Ops team", updated.DisplayName)

	list := listNamespaces(t, server, adminToken)
	assert.Equal(t, []string{"default", "ops", "payments"}, namespaceNames(list))
	require.NotNil(t, list.UnattachedStateDirs)
	assert.Empty(t, *list.UnattachedStateDirs)

	viewer := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-viewer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	list = listNamespaces(t, server, viewer.Key)
	require.Len(t, list.Namespaces, 1)
	assert.Equal(t, "payments", list.Namespaces[0].Name)
	assert.Equal(t, api.UserRoleViewer, list.Namespaces[0].Role)
	assert.Nil(t, list.UnattachedStateDirs, "only admins see unattached state directories")
	server.Client().Post("/api/v1/namespaces", api.CreateNamespaceRequest{Name: "mine"}).
		WithBearerToken(viewer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
	server.Client().Delete("/api/v1/namespaces/payments").
		WithBearerToken(viewer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)

	// A git checkout owns the files in it, so the delete is refused.
	gitDir := filepath.Join(server.Config.Paths.NamespacesDir, "ops", ".git")
	require.NoError(t, os.MkdirAll(gitDir, 0o750))
	server.Client().Delete("/api/v1/namespaces/ops").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusConflict).
		Send(t)
	require.NoError(t, os.RemoveAll(gitDir))

	server.Client().Delete("/api/v1/namespaces/ops").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNoContent).
		Send(t)
	assert.Equal(t, []string{"default", "payments"}, namespaceNames(listNamespaces(t, server, adminToken)))
	assert.NoDirExists(t, filepath.Join(server.Config.Paths.NamespacesDir, "ops"))
	server.Client().Delete("/api/v1/namespaces/ops").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNotFound).
		Send(t)
	server.Client().Delete("/api/v1/namespaces/default").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusConflict).
		Send(t)

	// The payments key had a role only through its grant.
	server.Client().Delete("/api/v1/namespaces/payments").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNoContent).
		Send(t)
	assert.NotContains(t, listAPIKeyNames(t, server, adminToken), "payments-viewer")
}

// The server that creates or restores a namespace serves it from the next
// request on, without waiting for its next check of the registry.
func TestNamespaceServedOnceCreated(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t)
	adminToken := getAdminToken(t, server)

	server.Client().Post("/api/v1/namespaces", api.CreateNamespaceRequest{Name: "ops"}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)
	server.Client().Get("/api/v1/dags?namespace=ops").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)

	stateDir := filepath.Join(server.Config.Paths.DataDir, "namespaces", "intraday")
	require.NoError(t, namespacerecord.Write(stateDir, namespacerecord.Record{ID: "an-intraday-id", Name: "intraday"}))
	server.Client().Post("/api/v1/namespaces/unattached/intraday/restore", nil).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	server.Client().Get("/api/v1/dags?namespace=intraday").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
}

// TestNamespacesOff proves that /namespaces answers as a path that does not
// exist while namespaces are off, a body that does not decode included.
// A server whose DAGs are read-only deletes no namespace, since a delete
// removes the namespace's DAG directory.
func TestDeleteNamespaceNeedsDAGWrites(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) {
		cfg.Server.Permissions[config.PermissionWriteDAGs] = false
	}, "payments")
	adminToken := getAdminToken(t, server)

	server.Client().Delete("/api/v1/namespaces/payments").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusForbidden).
		Send(t)
	_, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(context.Background(), "payments")
	require.NoError(t, err)
}

func TestNamespacesOff(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	absent := server.Client().Get("/api/v1/no-such-path").WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusNotFound, absent.Response.StatusCode())

	for _, request := range []*test.Request{
		server.Client().Get("/api/v1/namespaces"),
		server.Client().Post("/api/v1/namespaces", api.CreateNamespaceRequest{Name: "ops"}),
		server.Client().Post("/api/v1/namespaces", "not an object"),
		server.Client().Patch("/api/v1/namespaces/ops", api.UpdateNamespaceRequest{DisplayName: new("Ops")}),
		server.Client().Delete("/api/v1/namespaces/ops"),
		server.Client().Get("/api/v1/namespaces/migration-report"),
		// The paths of releases with projects stay closed too, also for a
		// remote node, as they were before the rename.
		server.Client().Get("/api/v1/projects?remoteNode=edge"),
		server.Client().Delete("/api/v1/projects/ops?remoteNode=edge"),
	} {
		resp := request.WithBearerToken(adminToken).Send(t)
		assert.Equal(t, absent.Response.StatusCode(), resp.Response.StatusCode())
		assert.Equal(t, absent.Body, resp.Body)
		assert.Equal(t, absent.Response.Header().Get("Content-Type"), resp.Response.Header().Get("Content-Type"))
	}
	assert.NoDirExists(t, filepath.Join(server.Config.Paths.NamespacesDir, "ops"))
}

// TestNamespacesMigrationReport proves that the report the migration recorded
// is served to admins only.
func TestNamespacesMigrationReport(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)
	recorded, found, err := migration.ReadReport(server.Config)
	require.NoError(t, err)
	require.True(t, found, "the first start records a report")

	resp := server.Client().Get("/api/v1/namespaces/migration-report").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var report api.MigrationReport
	resp.Unmarshal(t, &report)
	assert.Len(t, report.Namespaces, len(recorded.Namespaces))
	assert.Len(t, report.Moves, len(recorded.Moves))
	assert.Len(t, report.Attention, len(recorded.Attention))

	viewer := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-viewer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	server.Client().Get("/api/v1/namespaces/migration-report").
		WithBearerToken(viewer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
}

// TestUnattachedNamespaces proves Spec 102 "Changed on Disk" over the API: an
// admin restores the namespace that unattached state directories record,
// under the ID they record, or deletes those directories.
func TestUnattachedNamespaces(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)
	stateDir := func(name string) string {
		return filepath.Join(server.Config.Paths.DataDir, "namespaces", name)
	}
	for _, record := range []namespacerecord.Record{
		{ID: "an-intraday-id", Name: "intraday"},
		{ID: "a-billing-id", Name: "billing"},
	} {
		require.NoError(t, namespacerecord.Write(stateDir(record.Name), record))
	}
	list := listNamespaces(t, server, adminToken)
	require.NotNil(t, list.UnattachedStateDirs)
	assert.ElementsMatch(t, []api.UnattachedStateDir{
		{Path: stateDir("billing"), Name: "billing"},
		{Path: stateDir("intraday"), Name: "intraday"},
	}, *list.UnattachedStateDirs)

	viewer := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-viewer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	server.Client().Post("/api/v1/namespaces/unattached/intraday/restore", nil).
		WithBearerToken(viewer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
	server.Client().Delete("/api/v1/namespaces/unattached/billing").
		WithBearerToken(viewer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)

	resp := server.Client().Post("/api/v1/namespaces/unattached/intraday/restore", nil).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var restored api.Namespace
	resp.Unmarshal(t, &restored)
	assert.Equal(t, "intraday", restored.Name)
	registered, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(context.Background(), "intraday")
	require.NoError(t, err)
	assert.Equal(t, "an-intraday-id", registered.ID)

	server.Client().Delete("/api/v1/namespaces/unattached/billing").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNoContent).
		Send(t)
	assert.NoDirExists(t, stateDir("billing"))

	list = listNamespaces(t, server, adminToken)
	assert.Contains(t, namespaceNames(list), "intraday")
	assert.Empty(t, *list.UnattachedStateDirs)
	server.Client().Post("/api/v1/namespaces/unattached/intraday/restore", nil).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNotFound).
		Send(t)
	server.Client().Delete("/api/v1/namespaces/unattached/billing").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusNotFound).
		Send(t)
}

// TestNamespacesInPlaceFilesAndWarnings proves that the list of namespaces
// gives an admin, and no one else, each namespace's files that run in place
// and the warnings about the paths that namespaces use.
func TestNamespacesInPlaceFilesAndWarnings(t *testing.T) {
	t.Parallel()
	inPlace := filepath.Join(t.TempDir(), "etl.yaml")
	server := setupBuiltinAuthServerWith(t, append(namespacesOn(t, func(*config.Config) {}),
		test.WithBeforeServe(func(helper test.Helper) {
			_, err := namespaceregistry.New(helper.Config.Paths.DataDir).RegisterMigrated(context.Background(),
				namespace.CreateInput{Name: "legacy", MigratedFrom: "legacy", InPlaceFiles: []string{inPlace}})
			require.NoError(t, err)
		}))...)
	adminToken := getAdminToken(t, server)

	list := listNamespaces(t, server, adminToken)
	require.Equal(t, []string{"default", "legacy"}, namespaceNames(list))
	assert.Nil(t, list.Namespaces[0].InPlaceFiles)
	require.NotNil(t, list.Namespaces[1].InPlaceFiles)
	assert.Equal(t, []string{inPlace}, *list.Namespaces[1].InPlaceFiles)
	assert.NotNil(t, list.Warnings)

	viewer := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("legacy-viewer", api.NamespaceGrant{Namespace: "legacy", Role: api.UserRoleViewer}))
	list = listNamespaces(t, server, viewer.Key)
	require.Len(t, list.Namespaces, 1)
	assert.Nil(t, list.Namespaces[0].InPlaceFiles)
	assert.Nil(t, list.Warnings)
}

// TestAPIKeyGrantOnDeletingNamespace proves that no API key gets a grant on
// a namespace marked deleting, which the delete would not remove once it has
// removed the namespace's grants.
func TestAPIKeyGrantOnDeletingNamespace(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)
	registry := namespaceregistry.New(server.Config.Paths.DataDir)
	payments, err := registry.Get(context.Background(), "payments")
	require.NoError(t, err)
	_, err = registry.SetDeleting(context.Background(), payments.ID, true)
	require.NoError(t, err)

	server.Client().Post("/api/v1/api-keys",
		newNamespaceAPIKeyRequest("payments-viewer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusBadRequest).
		Send(t)
	assert.NotContains(t, listAPIKeyNames(t, server, adminToken), "payments-viewer")
}
