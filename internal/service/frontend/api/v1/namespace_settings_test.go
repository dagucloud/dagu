// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A namespace's base config, secrets, and notification routes are its own:
// a change through one namespace is not seen through another (Spec 102
// "Settings").
func TestNamespaceParam_SettingsStayInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)

	spec := "env:\n  - REGION: eu\n"
	server.Client().Put("/api/v1/settings/base-config?namespace=infra", api.UpdateBaseConfigJSONBody{Spec: spec}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	infraPaths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	written, err := os.ReadFile(filepath.Join(infraPaths.DAGsDir, "base.yaml"))
	require.NoError(t, err)
	assert.Equal(t, spec, string(written))
	assert.Equal(t, spec, baseConfigSpec(t, server, token, "/api/v1/settings/base-config?namespace=Infra"))
	assert.NotEqual(t, spec, baseConfigSpec(t, server, token, "/api/v1/settings/base-config"))
	assert.Empty(t, baseConfigSpec(t, server, token, "/api/v1/settings/base-config?namespace=payments"))

	value := "s3cret"
	server.Client().Post("/api/v1/secrets?namespace=infra", api.CreateSecretJSONRequestBody{
		Ref:          "db-password",
		ProviderType: api.CreateSecretRequestProviderTypeDaguManaged,
		Value:        &value,
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	assert.Equal(t, []string{"db-password"}, secretRefs(t, server, token, "/api/v1/secrets?namespace=infra"))
	assert.Empty(t, secretRefs(t, server, token, "/api/v1/secrets"))

	server.Client().Put("/api/v1/notification-routes/global?namespace=infra", api.UpdateGlobalNotificationRoutesJSONRequestBody{
		Enabled: true,
		Routes:  []api.NotificationRouteInput{},
	}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	assert.NotNil(t, savedRouteSetID(t, server, token, "/api/v1/notification-routes/global?namespace=infra"))
	assert.Nil(t, savedRouteSetID(t, server, token, "/api/v1/notification-routes/global"),
		"the default namespace's routes stay unsaved")
}

func baseConfigSpec(t *testing.T, server test.Server, token, path string) string {
	t.Helper()
	var body api.GetBaseConfig200JSONResponse
	server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	return body.Spec
}

func secretRefs(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	var body api.SecretListResponse
	server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	var refs []string
	for _, sec := range body.Secrets {
		refs = append(refs, sec.Ref)
	}
	return refs
}

// savedRouteSetID returns the ID of the route set at path, which is nil
// until the route set is saved.
func savedRouteSetID(t *testing.T, server test.Server, token, path string) *string {
	t.Helper()
	var body api.NotificationRouteSet
	server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	return body.Id
}

// A role in a namespace lets its holder change that namespace's settings, and
// no other namespace's (Spec 102 "Roles").
func TestNamespaceParam_SettingsNeedNamespaceRole(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	manager := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-manager",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleManager}))
	developer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper}))

	value := "v"
	createSecret := func(token, namespace string) int {
		return server.Client().Post("/api/v1/secrets?namespace="+namespace, api.CreateSecretJSONRequestBody{
			Ref:          "token-" + namespace,
			ProviderType: api.CreateSecretRequestProviderTypeDaguManaged,
			Value:        &value,
		}).WithBearerToken(token).Send(t).Response.StatusCode()
	}
	assert.Equal(t, http.StatusCreated, createSecret(manager.Key, "infra"))
	assert.Equal(t, http.StatusNotFound, createSecret(manager.Key, "payments"))
	assert.Equal(t, http.StatusNotFound, createSecret(manager.Key, "default"))
	assert.Equal(t, http.StatusForbidden, createSecret(developer.Key, "infra"))

	assert.Equal(t, "", baseConfigSpec(t, server, developer.Key, "/api/v1/settings/base-config?namespace=infra"))
	server.Client().Get("/api/v1/profiles/_global?namespace=infra").WithBearerToken(developer.Key).
		ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/profiles?namespace=infra").WithBearerToken(developer.Key).
		ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get("/api/v1/profiles?namespace=infra").WithBearerToken(manager.Key).
		ExpectStatus(http.StatusOK).Send(t)
}

// A namespace's saved views are its own, and a developer in the namespace
// saves, changes, and deletes them there (Spec 102 "Server-Wide and Namespace
// State").
func TestNamespaceParam_ViewsInNamespace(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	developer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper})).Key
	operator := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-operator",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleOperator})).Key

	var created api.View
	server.Client().Post("/api/v1/views?namespace=infra", api.ViewSpec{Name: "Nightly", IntervalDays: 1}).
		WithBearerToken(developer).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	assert.Equal(t, []string{"Nightly"}, viewNames(t, server, developer, "/api/v1/views?namespace=infra"))
	assert.Empty(t, viewNames(t, server, adminToken, "/api/v1/views"))

	server.Client().Put("/api/v1/views/"+created.Id+"?namespace=infra", api.ViewSpec{Name: "Hourly", IntervalDays: 1}).
		WithBearerToken(developer).ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, []string{"Hourly"}, viewNames(t, server, developer, "/api/v1/views?namespace=infra"))
	server.Client().Post("/api/v1/views?namespace=infra", api.ViewSpec{Name: "Ops", IntervalDays: 1}).
		WithBearerToken(operator).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Get("/api/v1/views?namespace=payments").
		WithBearerToken(developer).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete("/api/v1/views/" + created.Id + "?namespace=infra").
		WithBearerToken(developer).ExpectStatus(http.StatusNoContent).Send(t)
	assert.Empty(t, viewNames(t, server, developer, "/api/v1/views?namespace=infra"))
}

// A view saved for a workspace, which migration keeps in the default
// namespace, keeps the access that workspace gives: a caller with only the
// default namespace's viewer grant that migration adds does not see it, and
// the workspace's developer still changes it. In another namespace, the role
// there decides, whatever the workspace.
func TestNamespaceParam_WorkspaceViewStaysScoped(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: "ops"}).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	workspace := "ops"
	var scoped api.View
	server.Client().Post("/api/v1/views", api.ViewSpec{Name: "Ops", IntervalDays: 1, Workspace: &workspace}).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &scoped)
	server.Client().Post("/api/v1/views", api.ViewSpec{Name: "All", IntervalDays: 1}).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	fallback := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("default-viewer",
		api.NamespaceGrant{Namespace: "default", Role: api.UserRoleViewer})).Key
	request := newNamespaceAPIKeyRequest("ops-developer",
		api.NamespaceGrant{Namespace: "default", Role: api.UserRoleViewer},
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer})
	request.WorkspaceAccess.Grants = []api.WorkspaceGrant{{Workspace: "ops", Role: api.UserRoleDeveloper}}
	developer := createAPIKey(t, server, adminToken, request).Key

	assert.Equal(t, []string{"All"}, viewNames(t, server, fallback, "/api/v1/views"))
	assert.ElementsMatch(t, []string{"Ops", "All"}, viewNames(t, server, developer, "/api/v1/views"))
	server.Client().Put("/api/v1/views/"+scoped.Id, api.ViewSpec{Name: "Ops nightly", IntervalDays: 1, Workspace: &workspace}).
		WithBearerToken(developer).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Post("/api/v1/views?namespace=infra", api.ViewSpec{Name: "Ops", IntervalDays: 1, Workspace: &workspace}).
		WithBearerToken(developer).ExpectStatus(http.StatusForbidden).Send(t)
}

func viewNames(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	var body api.ListViews200JSONResponse
	server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	var names []string
	for _, v := range body.Views {
		names = append(names, v.Name)
	}
	return names
}

// A namespace's wiki is its own, and a caller with no role in a namespace gets
// 404 for its pages (Spec 102 "Wiki").
func TestNamespaceParam_WikiInNamespace(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	server.Client().Post("/api/v1/wiki?namespace=infra", api.CreateWikiPageJSONRequestBody{Id: "runbook", Content: "# Runbook\n"}).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	infraPaths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(infraPaths.DAGsDir, "wiki", "runbook.md"))
	server.Client().Get("/api/v1/wiki/page?namespace=infra&path=runbook").WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/wiki/page?path=runbook").WithBearerToken(adminToken).
		ExpectStatus(http.StatusNotFound).Send(t)

	viewer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	resp := namespaceGet(t, server, viewer.Key, "/api/v1/wiki/page?namespace=infra&path=runbook")
	assert.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), `namespace "infra" not found`)
}

// Webhook management addresses the webhooks of the namespace a request
// names, and an audit entry of the change names the namespace.
func TestNamespaceParam_WebhooksInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	})
	server.Client().Post("/api/v1/dags/etl/webhook?namespace=infra", nil).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t)

	_, err := namespaceWebhooks(t, server, "infra").GetByDAGName(server.Context, "etl")
	require.NoError(t, err)
	assert.Equal(t, []string{"etl"}, webhookDAGNames(t, server, token, "/api/v1/webhooks?namespace=infra"))
	assert.Empty(t, webhookDAGNames(t, server, token, "/api/v1/webhooks"))
	assert.Empty(t, webhookDAGNames(t, server, token, "/api/v1/webhooks?namespace=payments"))
	server.Client().Post("/api/v1/dags/etl/webhook/toggle?namespace=infra", api.ToggleDAGWebhookJSONRequestBody{Enabled: false}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/dags/etl/webhook?namespace=payments").WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).Send(t)

	audits, err := file.NewServerStores(server.Config).AuditStore(0)
	require.NoError(t, err)
	var entry *audit.Entry
	require.Eventually(t, func() bool {
		result, err := audits.Query(server.Context, audit.QueryFilter{Action: "webhook_create"})
		if err != nil || len(result.Entries) == 0 {
			return false
		}
		entry = result.Entries[0]
		return true
	}, 10*time.Second, 50*time.Millisecond)
	infra, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(server.Context, "infra")
	require.NoError(t, err)
	assert.Equal(t, infra.ID, entry.NamespaceID)
	assert.Equal(t, "infra", entry.Namespace)
}

// A public URL is managed in the namespace a request names. Two namespaces'
// webhooks for DAGs of the same name each keep their own URL, sender, and
// deliveries; the plan's limit counts the URLs of every namespace, which one
// relay connection holds; and a caller with no role in the namespace gets
// 404.
func TestNamespaceParam_PublicWebhooksInNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(*config.Config) {},
		test.WithServerOptions(frontend.WithLicenseManager(license.NewConnectedTestManager(license.FeatureRBAC, license.FeatureAudit))))
	relay := store.NewPublicWebhookStore(file.NewBackend(server.Config.Paths).Collection(persis.CollectionPublicWebhooks))
	path := func(suffix, namespace string) string {
		return "/api/v1/dags/etl/webhook/public" + suffix + "?namespace=" + namespace
	}
	webhook := func(namespace string) *auth.Webhook {
		hook, err := namespaceWebhooks(t, server, namespace).GetByDAGName(server.Context, "etl")
		require.NoError(t, err)
		return hook
	}
	for _, namespace := range []string{"payments", "infra"} {
		server.Client().Post("/api/v1/dags/etl/webhook?namespace="+namespace, nil).WithBearerToken(token).
			ExpectStatus(http.StatusCreated).Send(t)
	}

	server.Client().Post(path("", "infra"), nil).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	infra := webhook("infra")
	require.NotNil(t, infra.Public)
	assert.Nil(t, webhook("payments").Public)
	server.Client().Get(path("", "payments")).WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)

	require.NoError(t, relay.SetStatus(server.Context, publicwebhook.Status{Connected: true, URL: relayURL, MaxHooks: 1}))
	require.NoError(t, relay.AddDelivery(server.Context, infra.ID, publicwebhook.Delivery{
		ID: "delivery-1", Received: time.Now().UTC(), Outcome: publicwebhook.OutcomeStarted,
	}))
	var details api.WebhookPublicDetails
	server.Client().Get(path("", "infra")).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.NotNil(t, details.Url)
	assert.Equal(t, relayURL+"/"+infra.Public.Token, *details.Url)
	require.Len(t, details.Deliveries, 1)
	resp := server.Client().Post(path("", "payments"), nil).WithBearerToken(token).Send(t)
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "the plan allows 1 public webhook URLs")

	server.Client().Put(path("/sender", "infra"), api.WebhookPublicSenderRequest{Sender: new(api.WebhookPublicSenderGithub)}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, string(api.WebhookPublicSenderGithub), webhook("infra").Public.Sender)
	server.Client().Post(path("/regenerate", "infra"), nil).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	assert.NotEqual(t, infra.Public.Token, webhook("infra").Public.Token)
	require.NoError(t, relay.AddMissed(server.Context, infra.ID, 1, 0, time.Now().UTC()))
	server.Client().Delete(path("/missed", "infra")).WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
	log, err := relay.Log(server.Context, infra.ID)
	require.NoError(t, err)
	assert.Zero(t, log.Missed.Expired)

	developer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-developer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleDeveloper}))
	resp = server.Client().Get(path("", "infra")).WithBearerToken(developer.Key).Send(t)
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), `namespace "infra" not found`)

	server.Client().Delete(path("", "infra")).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	assert.Nil(t, webhook("infra").Public)
	server.Client().Post(path("", "payments"), nil).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	assert.NotNil(t, webhook("payments").Public)
}

func webhookDAGNames(t *testing.T, server test.Server, token, path string) []string {
	t.Helper()
	var body api.WebhookListResponse
	server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	var names []string
	for _, hook := range body.Webhooks {
		names = append(names, hook.DagName)
	}
	return names
}

// A channel that only another namespace's routes name cannot be deleted, and
// a developer of that namespace sees the channels its routes can name, without
// their delivery details (Spec 102 "Settings").
func TestNamespaceParam_ChannelsUsedByNamespace(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	var channel api.NotificationChannel
	server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Ops",
		Type:    api.NotificationProviderTypeWebhook,
		Enabled: true,
		Webhook: &api.NotificationWebhookTargetInput{Url: new("https://hooks.example.com/T000/secret")},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &channel)
	server.Client().Put("/api/v1/notification-routes/global?namespace=infra", api.UpdateGlobalNotificationRoutesJSONRequestBody{
		Enabled: true,
		Routes:  []api.NotificationRouteInput{{ChannelId: channel.Id, Enabled: true}},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	developer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper}))
	listed := server.Client().Get("/api/v1/notification-channels?namespace=infra").
		WithBearerToken(developer.Key).ExpectStatus(http.StatusOK).Send(t)
	assert.Contains(t, listed.Body, channel.Id)
	assert.NotContains(t, listed.Body, "hooks.example.com")
	server.Client().Get("/api/v1/notification-settings?namespace=infra").
		WithBearerToken(developer.Key).ExpectStatus(http.StatusOK).Send(t)

	resp := server.Client().Delete("/api/v1/notification-channels/" + channel.Id).WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusConflict, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "namespace infra")
}

// A webhook is never made for a library DAG, which no webhook URL reaches,
// and a namespace's secret takes no workspace, which its runs never read.
func TestNamespaceParam_RefusesUnreachableSettings(t *testing.T) {
	t.Parallel()
	library := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(library, "shared.yaml"), []byte(namespaceTestDAG), 0o600))
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Paths.AltDAGsDir = library
	})

	server.Client().Post("/api/v1/dags/shared/webhook?namespace=infra", nil).WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).Send(t)

	value, workspace := "v", "ops"
	server.Client().Post("/api/v1/secrets?namespace=infra", api.CreateSecretJSONRequestBody{
		Ref:          "scoped",
		ProviderType: api.CreateSecretRequestProviderTypeDaguManaged,
		Value:        &value,
		Workspace:    &workspace,
	}).WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
}

// A missing namespace, one with no DAG directory and no DAG running in place,
// reads no base config, and a write is refused rather than bring its DAG
// directory back.
func TestNamespaceParam_BaseConfigOfMissingNamespace(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(*config.Config) {}, "gone")
	token := getAdminToken(t, server)
	paths, err := server.Config.NamespacePaths("gone")
	require.NoError(t, err)
	require.NoDirExists(t, paths.DAGsDir)

	assert.Empty(t, baseConfigSpec(t, server, token, "/api/v1/settings/base-config?namespace=gone"))
	resp := server.Client().Put("/api/v1/settings/base-config?namespace=gone", api.UpdateBaseConfigJSONBody{Spec: "env: []\n"}).
		WithBearerToken(token).Send(t)
	assert.Equal(t, http.StatusConflict, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "namespace gone is missing")
	assert.NoDirExists(t, paths.DAGsDir)
}

// A namespace's git sync settings are its own, set only by an admin and
// applied at once: read-only mode refuses DAG edits in that namespace alone.
// A developer of the namespace reads them and learns only whether each
// credential is set; no response, audit entry, or file holds the token.
// Settings that would sync another namespace's path are refused (Spec 102
// "Git Sync").
func TestNamespaceParam_GitSyncSettings(t *testing.T) {
	t.Parallel()
	server, admin := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	})
	developer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper})).Key
	const token = "s3cret-token"
	settings := api.UpdateSyncConfigJSONRequestBody{
		Enabled:    new(true),
		Repository: new("https://example.com/acme/dags.git"),
		Branch:     new("main"),
		Path:       new("infra"),
		Auth:       &api.SyncAuthConfig{Type: api.SyncAuthConfigTypeToken, Token: new(token)},
	}

	resp := server.Client().Post("/api/v1/sync/pull?namespace=infra", nil).WithBearerToken(developer).Send(t)
	assert.Equal(t, http.StatusServiceUnavailable, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "git sync is off for namespace infra")
	server.Client().Put("/api/v1/sync/config?namespace=infra", settings).WithBearerToken(developer).
		ExpectStatus(http.StatusForbidden).Send(t)
	resp = server.Client().Put("/api/v1/sync/config?namespace=infra", settings).WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t)
	assert.NotContains(t, resp.Body, token)

	var saved api.SyncConfigResponse
	resp = server.Client().Get("/api/v1/sync/config?namespace=infra").WithBearerToken(developer).
		ExpectStatus(http.StatusOK).Send(t)
	resp.Unmarshal(t, &saved)
	assert.NotContains(t, resp.Body, token)
	assert.Equal(t, "infra", *saved.Path)
	require.NotNil(t, saved.Auth)
	assert.True(t, *saved.Auth.TokenSet)
	assert.False(t, *saved.Auth.SshKeySet)
	server.Client().Get("/api/v1/sync/config?namespace=payments").WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &saved)
	assert.False(t, saved.Enabled)

	spec := "steps:\n  - run: echo hello\n"
	createDAG := func(namespace, name string) int {
		return server.Client().Post("/api/v1/dags?namespace="+namespace, api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
			WithBearerToken(admin).Send(t).Response.StatusCode()
	}
	assert.Equal(t, http.StatusForbidden, createDAG("infra", "blocked"), "push is off, so the namespace is read-only")
	assert.Equal(t, http.StatusCreated, createDAG("payments", "allowed"))
	server.Client().Put("/api/v1/sync/config?namespace=infra", api.UpdateSyncConfigJSONRequestBody{PushEnabled: new(true)}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, http.StatusCreated, createDAG("infra", "allowed"))

	overlap := settings
	overlap.Repository = new("https://EXAMPLE.com/acme/dags")
	overlap.Path = new("infra/payments")
	resp = server.Client().Put("/api/v1/sync/config?namespace=payments", overlap).WithBearerToken(admin).
		ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Contains(t, errorMessage(t, resp), "that namespace infra syncs")
	keyFile := settings
	keyFile.Path = new("payments")
	keyFile.Auth = &api.SyncAuthConfig{Type: api.SyncAuthConfigTypeSsh, SshKeyPath: new("/etc/dagu/id_ed25519")}
	resp = server.Client().Put("/api/v1/sync/config?namespace=payments", keyFile).WithBearerToken(admin).
		ExpectStatus(http.StatusBadRequest).Send(t)
	assert.Contains(t, errorMessage(t, resp), "auth.sshKey")

	audits, err := file.NewServerStores(server.Config).AuditStore(0)
	require.NoError(t, err)
	var entries []*audit.Entry
	require.Eventually(t, func() bool {
		result, err := audits.Query(server.Context, audit.QueryFilter{Action: "sync_config_update"})
		entries = nil
		if err == nil {
			entries = result.Entries
		}
		return len(entries) == 2
	}, 10*time.Second, 50*time.Millisecond)
	for _, entry := range entries {
		assert.Equal(t, "infra", entry.Namespace)
		assert.NotContains(t, entry.Details, token)
	}
	assert.Contains(t, entries[0].Details+entries[1].Details, `"credentials_changed":["token"]`)

	for _, dir := range []string{server.Config.Paths.DataDir, server.Config.Paths.DAGsDir} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			// A lock file holds no data, and Windows refuses to read one
			// while the server holds its lock.
			if err != nil || entry.IsDir() || filepath.Ext(path) == ".flock" {
				return err
			}
			data, err := os.ReadFile(path) // #nosec G304 -- the test server's own files.
			if err != nil {
				return err
			}
			assert.NotContains(t, string(data), token, path)
			return nil
		}))
	}
}

// A namespace sync that neither pushes nor syncs on a schedule still imports:
// a member who may edit the namespace's DAGs pulls by hand, while read-only
// mode keeps refusing publishing (Spec 102 "Git Sync").
func TestNamespaceParam_GitSyncReadOnlyPull(t *testing.T) {
	t.Parallel()
	server, admin := setupNamespaceDAGsServer(t)
	developer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper})).Key
	viewer := createAPIKey(t, server, admin, newNamespaceAPIKeyRequest("infra-viewer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer})).Key

	remote := filepath.Join(t.TempDir(), "remote")
	repo, err := git.PlainInit(remote, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	require.NoError(t, os.MkdirAll(filepath.Join(remote, "infra"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(remote, "infra", "imported.yaml"), []byte(namespaceTestDAG), 0o600))
	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add("infra/imported.yaml")
	require.NoError(t, err)
	_, err = wt.Commit("add imported", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
	})
	require.NoError(t, err)

	server.Client().Put("/api/v1/sync/config?namespace=infra", api.UpdateSyncConfigJSONRequestBody{
		Enabled: new(true), Repository: new(remote), Branch: new("main"), Path: new("infra"),
	}).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	// The clone is made beforehand where the sync keeps it.
	_, err = git.PlainClone(filepath.Join(paths.StateDir, "gitsync", "repo"), false, &git.CloneOptions{
		URL: remote, ReferenceName: plumbing.NewBranchReferenceName("main"), SingleBranch: true,
	})
	require.NoError(t, err)

	server.Client().Post("/api/v1/sync/pull?namespace=infra", nil).WithBearerToken(viewer).
		ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/sync/pull?namespace=infra", nil).WithBearerToken(developer).
		ExpectStatus(http.StatusOK).Send(t)
	assert.FileExists(t, filepath.Join(paths.DAGsDir, "imported.yaml"))

	resp := server.Client().Post("/api/v1/sync/publish-all?namespace=infra", api.SyncPublishAllRequest{}).
		WithBearerToken(developer).ExpectStatus(http.StatusForbidden).Send(t)
	assert.Contains(t, errorMessage(t, resp), "read-only mode")
}

// A channel delete fails closed: while a namespace's route set cannot be
// read, the delete answers 503 naming the namespace and the channel stays.
func TestNamespaceParam_ChannelDeleteNeedsReadableRoutes(t *testing.T) {
	t.Parallel()
	server, adminToken := setupNamespaceDAGsServer(t)
	var channel api.NotificationChannel
	server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Ops",
		Type:    api.NotificationProviderTypeWebhook,
		Enabled: true,
		Webhook: &api.NotificationWebhookTargetInput{Url: new("https://hooks.example.com/T000/secret")},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &channel)
	server.Client().Put("/api/v1/notification-routes/global?namespace=infra", api.UpdateGlobalNotificationRoutesJSONRequestBody{
		Enabled: true,
		Routes:  []api.NotificationRouteInput{},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	paths, err := file.NamespaceStorePaths(server.Config, "infra")
	require.NoError(t, err)
	routes := filepath.Join(paths.SettingsDir, "notifications", "routes", "global.json")
	require.FileExists(t, routes)
	require.NoError(t, os.WriteFile(routes, []byte("{not json"), 0o600))

	resp := server.Client().Delete("/api/v1/notification-channels/" + channel.Id).WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusServiceUnavailable, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "namespace infra")
	server.Client().Get("/api/v1/notification-channels/" + channel.Id).WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t)
}
