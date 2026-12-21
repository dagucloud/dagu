// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupNamespacesAuthServer starts a server with namespaces on and registers
// the named namespaces. The default namespace gets no example DAGs.
func setupNamespacesAuthServer(t *testing.T, namespaces ...string) test.Server {
	t.Helper()
	return setupNamespacesAuthServerWith(t, func(*config.Config) {}, namespaces...)
}

// setupNamespacesAuthServerWith is setupNamespacesAuthServer with mutate also
// applied to the configuration.
func setupNamespacesAuthServerWith(t *testing.T, mutate func(*config.Config), namespaces ...string) test.Server {
	t.Helper()
	return setupBuiltinAuthServerWith(t, namespacesOn(t, mutate, namespaces...)...)
}

// namespacesOn returns the options of a server with namespaces on, mutate
// applied to its configuration, and namespaces registered before it starts.
func namespacesOn(t *testing.T, mutate func(*config.Config), namespaces ...string) []test.HelperOption {
	t.Helper()
	return []test.HelperOption{
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.NamespacesEnabled = true
			cfg.Core.SkipExamples = true
			mutate(cfg)
		}),
		// The server opens the namespaces registered when it starts; one
		// registered later waits for the registry watch.
		test.WithBeforeServe(func(helper test.Helper) {
			registry := namespaceregistry.New(helper.Config.Paths.DataDir)
			for _, name := range namespaces {
				_, err := registry.Create(context.Background(), namespace.CreateInput{Name: name})
				require.NoError(t, err)
			}
		}),
	}
}

// newNamespaceAPIKeyRequest returns a request for a key whose only roles are
// grants on namespaces: viewer limited to no workspace, plus the grants.
func newNamespaceAPIKeyRequest(name string, grants ...api.NamespaceGrant) api.CreateAPIKeyRequest {
	request := newCreateAPIKeyRequest(name, api.UserRoleViewer)
	request.WorkspaceAccess = &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}}
	request.NamespaceGrants = &grants
	return request
}

func createAPIKey(t *testing.T, server test.Server, token string, request api.CreateAPIKeyRequest) api.CreateAPIKeyResponse {
	t.Helper()
	resp := server.Client().Post("/api/v1/api-keys", request).
		WithBearerToken(token).
		ExpectStatus(http.StatusCreated).
		Send(t)
	var result api.CreateAPIKeyResponse
	resp.Unmarshal(t, &result)
	return result
}

func listAPIKeyNames(t *testing.T, server test.Server, token string) []string {
	t.Helper()
	resp := server.Client().Get("/api/v1/api-keys").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).
		Send(t)
	var result api.APIKeysListResponse
	resp.Unmarshal(t, &result)
	names := make([]string, 0, len(result.ApiKeys))
	for _, key := range result.ApiKeys {
		names = append(names, key.Name)
	}
	return names
}

// createNamespaceManagerKey creates a key that is manager of payments and
// viewer of infra, so it sees both namespaces but manages only payments.
func createNamespaceManagerKey(t *testing.T, server test.Server, adminToken string) api.CreateAPIKeyResponse {
	t.Helper()
	return createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-manager",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleManager},
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer}))
}

// A manager of namespace X creates an API key limited to X, and cannot create
// one with a server-wide role or a grant on a namespace where it is not
// manager (RFC 003 criterion 33). The manager here calls with an API key,
// whose grants reach the request's user.
func TestAPIKeys_NamespaceManagerCreatesNamespaceKeys(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra", "hidden")
	adminToken := getAdminToken(t, server)

	manager := createNamespaceManagerKey(t, server, adminToken)
	require.NotNil(t, manager.ApiKey.NamespaceGrants)
	assert.ElementsMatch(t, api.NamespaceGrants{
		{Namespace: "payments", Role: api.UserRoleManager},
		{Namespace: "infra", Role: api.UserRoleViewer},
	}, *manager.ApiKey.NamespaceGrants)

	created := createAPIKey(t, server, manager.Key,
		newNamespaceAPIKeyRequest("payments-runner", api.NamespaceGrant{Namespace: "Payments", Role: api.UserRoleOperator}))
	require.NotNil(t, created.ApiKey.NamespaceGrants)
	assert.Equal(t, api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleOperator}}, *created.ApiKey.NamespaceGrants)
	// Grants go up to the manager role, which the caller already holds there.
	createAPIKey(t, server, manager.Key,
		newNamespaceAPIKeyRequest("payments-deputy", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleManager}))

	refused := []struct {
		name    string
		request api.CreateAPIKeyRequest
		status  int
	}{
		{"ServerWideRole", newCreateAPIKeyRequest("server-wide", api.UserRoleViewer), http.StatusForbidden},
		{"GrantOnOtherNamespace", newNamespaceAPIKeyRequest("infra-runner",
			api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleOperator}), http.StatusForbidden},
		{"GrantOnBothNamespaces", newNamespaceAPIKeyRequest("both",
			api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator},
			api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer}), http.StatusForbidden},
		{"MissingNamespace", newNamespaceAPIKeyRequest("missing",
			api.NamespaceGrant{Namespace: "missing", Role: api.UserRoleViewer}), http.StatusBadRequest},
		// A namespace the caller cannot see answers as a missing one.
		{"HiddenNamespace", newNamespaceAPIKeyRequest("hidden",
			api.NamespaceGrant{Namespace: "hidden", Role: api.UserRoleViewer}), http.StatusBadRequest},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			server.Client().Post("/api/v1/api-keys", tc.request).
				WithBearerToken(manager.Key).
				ExpectStatus(tc.status).
				Send(t)
		})
	}

	ownedByOther := newNamespaceAPIKeyRequest("owned", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})
	ownedByOther.AttributionClass = api.CreateAPIKeyRequestAttributionClassUserOwned
	otherUser := "another-user"
	ownedByOther.OwnerUserId = &otherUser
	server.Client().Post("/api/v1/api-keys", ownedByOther).
		WithBearerToken(manager.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
}

// A namespace manager sees, changes, and deletes only the keys it manages, and
// cannot change one into a key it does not manage.
func TestAPIKeys_NamespaceManagerManagesOnlyItsKeys(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)

	manager := createNamespaceManagerKey(t, server, adminToken)
	runner := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-runner", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator}))
	serverWide := createAPIKey(t, server, adminToken, newCreateAPIKeyRequest("server-wide", api.UserRoleOperator))
	createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("infra-runner", api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleOperator}))

	// The manager key itself has a grant on infra, which it does not manage.
	assert.Equal(t, []string{"payments-runner"}, listAPIKeyNames(t, server, manager.Key))
	assert.Len(t, listAPIKeyNames(t, server, adminToken), 4)

	runnerPath := "/api/v1/api-keys/" + runner.ApiKey.Id
	developer := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleDeveloper}}
	resp := server.Client().Patch(runnerPath, api.UpdateAPIKeyRequest{NamespaceGrants: &developer}).
		WithBearerToken(manager.Key).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.APIKeyResponse
	resp.Unmarshal(t, &updated)
	require.NotNil(t, updated.ApiKey.NamespaceGrants)
	assert.Equal(t, developer, *updated.ApiKey.NamespaceGrants)

	withInfra := api.NamespaceGrants{
		{Namespace: "payments", Role: api.UserRoleDeveloper},
		{Namespace: "infra", Role: api.UserRoleViewer},
	}
	server.Client().Patch(runnerPath, api.UpdateAPIKeyRequest{NamespaceGrants: &withInfra}).
		WithBearerToken(manager.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
	server.Client().Patch(runnerPath, api.UpdateAPIKeyRequest{
		WorkspaceAccess: &api.WorkspaceAccess{All: true, Grants: []api.WorkspaceGrant{}},
	}).WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)

	serverWidePath := "/api/v1/api-keys/" + serverWide.ApiKey.Id
	server.Client().Get(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	name := "renamed"
	server.Client().Patch(serverWidePath, api.UpdateAPIKeyRequest{Name: &name}).
		WithBearerToken(manager.Key).
		ExpectStatus(http.StatusNotFound).
		Send(t)
	server.Client().Delete(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete(runnerPath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNoContent).Send(t)
	assert.Empty(t, listAPIKeyNames(t, server, manager.Key))
}

// A service-account key is listed, read, and managed with its account's
// access, also when the key's stored copy is narrower: a namespace manager
// loses a key whose account gained a server-wide role.
func TestAPIKeys_NamespaceManagerUsesAccountAccess(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)
	manager := createNamespaceManagerKey(t, server, adminToken)
	runner := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-runner", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator}))
	assert.Equal(t, []string{"payments-runner"}, listAPIKeyNames(t, server, manager.Key))

	accounts := persisfile.NewServerStores(server.Config).ServiceAccountStore()
	account, err := accounts.GetByID(context.Background(), *runner.ApiKey.ServiceAccountId)
	require.NoError(t, err)
	account.WorkspaceAccess = auth.AllWorkspaceAccess()
	account.NamespaceGrants = nil
	require.NoError(t, accounts.Update(context.Background(), account))

	assert.Empty(t, listAPIKeyNames(t, server, manager.Key))
	runnerPath := "/api/v1/api-keys/" + runner.ApiKey.Id
	server.Client().Get(runnerPath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(runnerPath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	var got api.APIKeyResponse
	server.Client().Get(runnerPath).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)
	assert.True(t, got.ApiKey.WorkspaceAccess.All)
}

// A key owned by another user needs an admin, even when its grants name only
// namespaces the caller manages: a manager must not change what a key acting
// as that user may do.
func TestAPIKeys_NamespaceManagerCannotManageAnotherUsersKey(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)
	var login api.LoginResponse
	resp.Unmarshal(t, &login)

	manager := createNamespaceManagerKey(t, server, login.Token)
	owned := newNamespaceAPIKeyRequest("admin-owned", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})
	owned.AttributionClass = api.CreateAPIKeyRequestAttributionClassUserOwned
	owned.OwnerUserId = &login.User.Id
	created := createAPIKey(t, server, login.Token, owned)
	path := "/api/v1/api-keys/" + created.ApiKey.Id

	assert.Empty(t, listAPIKeyNames(t, server, manager.Key))
	server.Client().Get(path).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	raised := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleManager}}
	server.Client().Patch(path, api.UpdateAPIKeyRequest{NamespaceGrants: &raised}).
		WithBearerToken(manager.Key).
		ExpectStatus(http.StatusNotFound).
		Send(t)
	server.Client().Delete(path).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
}

// A key without the manager role in any namespace still needs an admin.
func TestAPIKeys_NamespaceRolesBelowManagerNeedAdmin(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)

	developer := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("payments-developer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleDeveloper}))

	server.Client().Get("/api/v1/api-keys").WithBearerToken(developer.Key).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/api-keys",
		newNamespaceAPIKeyRequest("viewer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).
		WithBearerToken(developer.Key).
		ExpectStatus(http.StatusForbidden).
		Send(t)
}

// Clients of releases with projects send grants as projectGrants. A key's
// grants change by them, and a request that also gives namespaceGrants must
// give the same grants.
func TestAPIKeys_ProjectGrants(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)
	key := createAPIKey(t, server, adminToken,
		newNamespaceAPIKeyRequest("runner", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator}))
	path := "/api/v1/api-keys/" + key.ApiKey.Id

	legacy := []api.LegacyNamespaceGrant{{Project: "infra", Role: api.UserRoleViewer}}
	resp := server.Client().Patch(path, api.UpdateAPIKeyRequest{ProjectGrants: &legacy}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.APIKeyResponse
	resp.Unmarshal(t, &updated)
	require.NotNil(t, updated.ApiKey.NamespaceGrants)
	assert.Equal(t, api.NamespaceGrants{{Namespace: "infra", Role: api.UserRoleViewer}}, *updated.ApiKey.NamespaceGrants)

	payments := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleViewer}}
	server.Client().Patch(path, api.UpdateAPIKeyRequest{NamespaceGrants: &payments, ProjectGrants: &legacy}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusBadRequest).
		Send(t)
}

// While namespaces are off, the API neither reads nor returns namespace grants.
func TestAPIKeys_NamespaceGrantsIgnoredWhileNamespacesOff(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)

	request := newCreateAPIKeyRequest("plain", api.UserRoleOperator)
	request.NamespaceGrants = &api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleManager}}
	created := createAPIKey(t, server, adminToken, request)
	assert.Nil(t, created.ApiKey.NamespaceGrants)

	resp := server.Client().Get("/api/v1/api-keys/" + created.ApiKey.Id).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var got api.APIKeyResponse
	resp.Unmarshal(t, &got)
	assert.Nil(t, got.ApiKey.NamespaceGrants)
	assert.True(t, got.ApiKey.WorkspaceAccess.All)
}

// A user's key answers its effective access under its owner's current
// access, and a request with the key has the roles that access gives: the
// namespaces the key lists are those of its effective grants, with their roles.
func TestAPIKeys_UserKeyEffectiveAccess(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)
	ownerGrants := api.NamespaceGrants{
		{Namespace: "payments", Role: api.UserRoleViewer},
		{Namespace: "infra", Role: api.UserRoleManager},
	}
	resp := server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username:        "alice",
		Password:        "alicepass123",
		Role:            api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		NamespaceGrants: &ownerGrants,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	var owner api.UserResponse
	resp.Unmarshal(t, &owner)

	request := newNamespaceAPIKeyRequest("alice-laptop",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleDeveloper},
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleOperator})
	request.AttributionClass = api.CreateAPIKeyRequestAttributionClassUserOwned
	request.OwnerUserId = &owner.User.Id
	created := createAPIKey(t, server, adminToken, request)

	var got api.APIKeyResponse
	server.Client().Get("/api/v1/api-keys/"+created.ApiKey.Id).
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)
	require.NotNil(t, got.ApiKey.EffectiveAccess)
	require.NotNil(t, got.ApiKey.EffectiveAccess.NamespaceGrants)
	effective := *got.ApiKey.EffectiveAccess.NamespaceGrants
	assert.ElementsMatch(t, api.NamespaceGrants{
		{Namespace: "payments", Role: api.UserRoleViewer},
		{Namespace: "infra", Role: api.UserRoleOperator},
	}, effective)
	assert.ElementsMatch(t, *request.NamespaceGrants, *got.ApiKey.NamespaceGrants, "the key's own grants stay as set")
	assert.Equal(t, created.ApiKey.EffectiveAccess, got.ApiKey.EffectiveAccess)

	var namespaces api.NamespaceListResponse
	server.Client().Get("/api/v1/namespaces").
		WithBearerToken(created.Key).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &namespaces)
	roles := make(api.NamespaceGrants, 0, len(namespaces.Namespaces))
	for _, namespace := range namespaces.Namespaces {
		roles = append(roles, api.NamespaceGrant{Namespace: namespace.Name, Role: namespace.Role})
	}
	assert.ElementsMatch(t, effective, roles)
}
