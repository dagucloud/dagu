// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newNamespaceUserRequest returns a request for a user whose only roles are
// grants on namespaces: no server-wide role, and the grants.
func newNamespaceUserRequest(username string, grants ...api.NamespaceGrant) api.CreateUserRequest {
	return api.CreateUserRequest{
		Username:        username,
		Password:        "testpass123",
		NamespaceGrants: &grants,
	}
}

func createUser(t *testing.T, server test.Server, token string, request api.CreateUserRequest) api.User {
	t.Helper()
	resp := server.Client().Post("/api/v1/users", request).
		WithBearerToken(token).
		ExpectStatus(http.StatusCreated).
		Send(t)
	var result api.UserResponse
	resp.Unmarshal(t, &result)
	return result.User
}

func namespaceRoles(t *testing.T, server test.Server, token string) map[string]api.UserRole {
	t.Helper()
	resp := server.Client().Get("/api/v1/namespaces").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).
		Send(t)
	var result api.NamespaceListResponse
	resp.Unmarshal(t, &result)
	roles := make(map[string]api.UserRole, len(result.Namespaces))
	for _, namespace := range result.Namespaces {
		roles[namespace.Name] = namespace.Role
	}
	return roles
}

// An admin grants a user roles in single namespaces; the user then sees only
// those namespaces, with the granted roles.
func TestUsers_NamespaceGrants(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)

	created := createUser(t, server, adminToken, newNamespaceUserRequest("alice",
		api.NamespaceGrant{Namespace: "Payments", Role: api.UserRoleDeveloper}))
	assert.Nil(t, created.Role)
	require.NotNil(t, created.NamespaceGrants)
	assert.Equal(t, api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleDeveloper}}, *created.NamespaceGrants)

	userToken := loginAndGetToken(t, server, "alice", "testpass123")
	assert.Equal(t, map[string]api.UserRole{"payments": api.UserRoleDeveloper}, namespaceRoles(t, server, userToken))

	grants := api.NamespaceGrants{{Namespace: "infra", Role: api.UserRoleOperator}}
	resp := server.Client().Patch("/api/v1/users/"+created.Id, api.UpdateUserRequest{NamespaceGrants: &grants}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.UserResponse
	resp.Unmarshal(t, &updated)
	require.NotNil(t, updated.User.NamespaceGrants)
	assert.Equal(t, grants, *updated.User.NamespaceGrants)

	resp = server.Client().Get("/api/v1/users/" + created.Id).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var read api.UserResponse
	resp.Unmarshal(t, &read)
	require.NotNil(t, read.User.NamespaceGrants)
	assert.Equal(t, grants, *read.User.NamespaceGrants)
	assert.Equal(t, map[string]api.UserRole{"infra": api.UserRoleOperator}, namespaceRoles(t, server, userToken))

	refused := []struct {
		name    string
		request api.CreateUserRequest
	}{
		{"MissingNamespace", newNamespaceUserRequest("bob", api.NamespaceGrant{Namespace: "missing", Role: api.UserRoleViewer})},
		{"AdminGrant", newNamespaceUserRequest("carol", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleAdmin})},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			server.Client().Post("/api/v1/users", tc.request).
				WithBearerToken(adminToken).
				ExpectStatus(http.StatusBadRequest).
				Send(t)
		})
	}
}

// A user's server-wide role is set with role and removed with clearRole; a
// user without one has only the roles of its grants, and the API leaves its
// role out.
func TestUsers_ServerWideRole(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)

	created := createUser(t, server, adminToken, api.CreateUserRequest{
		Username: "alice",
		Password: "testpass123",
		Role:     new(api.UserRoleOperator),
	})
	require.NotNil(t, created.Role)
	assert.Equal(t, api.UserRoleOperator, *created.Role)

	grants := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleDeveloper}}
	update := func(request api.UpdateUserRequest, status int) api.User {
		t.Helper()
		resp := server.Client().Patch("/api/v1/users/"+created.Id, request).
			WithBearerToken(adminToken).
			ExpectStatus(status).
			Send(t)
		var result api.UserResponse
		resp.Unmarshal(t, &result)
		return result.User
	}

	// Without grants, removing the role would leave the user no role at all.
	update(api.UpdateUserRequest{ClearRole: new(true)}, http.StatusBadRequest)
	update(api.UpdateUserRequest{Role: new(api.UserRoleViewer), ClearRole: new(true)}, http.StatusBadRequest)

	updated := update(api.UpdateUserRequest{ClearRole: new(true), NamespaceGrants: &grants}, http.StatusOK)
	assert.Nil(t, updated.Role)
	require.NotNil(t, updated.NamespaceGrants)
	assert.Equal(t, grants, *updated.NamespaceGrants)
	userToken := loginAndGetToken(t, server, "alice", "testpass123")
	assert.Equal(t, map[string]api.UserRole{"payments": api.UserRoleDeveloper}, namespaceRoles(t, server, userToken))

	// Setting a role again makes it server-wide and keeps the grants.
	updated = update(api.UpdateUserRequest{Role: new(api.UserRoleViewer)}, http.StatusOK)
	require.NotNil(t, updated.Role)
	assert.Equal(t, api.UserRoleViewer, *updated.Role)
	require.NotNil(t, updated.NamespaceGrants)
	assert.Equal(t, grants, *updated.NamespaceGrants)

	server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username: "carol",
		Password: "testpass123",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusBadRequest).Send(t)
}

// A v2 client limits a user, an API key, or a service account to some
// workspaces with workspaceAccess, which v3.0 removed. Dropping the field
// would give the role it sends in every namespace, so a create or change of
// any of them that sends it is refused, and the account keeps the access it
// had.
func TestUsers_RefuseWorkspaceAccess(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)

	grant := api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleDeveloper}
	user := createUser(t, server, adminToken, newNamespaceUserRequest("alice", grant))
	key := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("ci", grant)).ApiKey
	var account api.ServiceAccountResponse
	server.Client().Post("/api/v1/service-accounts", api.CreateServiceAccountRequest{
		Name: "robot", NamespaceGrants: &api.NamespaceGrants{grant},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &account)
	// withLegacyAccess adds the access of a v2 viewer limited to no
	// workspace, with a grant on payments.
	withLegacyAccess := func(fields map[string]any) map[string]any {
		fields["role"] = "viewer"
		fields["workspaceAccess"] = map[string]any{"all": false, "grants": []any{}}
		fields["namespaceGrants"] = []api.NamespaceGrant{grant}
		return fields
	}

	for name, request := range map[string]*test.Request{
		"CreateUser": server.Client().Post("/api/v1/users", withLegacyAccess(map[string]any{
			"username": "bob",
			"password": "testpass123",
		})),
		"UpdateUser": server.Client().Patch("/api/v1/users/"+user.Id, withLegacyAccess(map[string]any{})),
		"CreateAPIKey": server.Client().Post("/api/v1/api-keys", withLegacyAccess(map[string]any{
			"name":             "deploy",
			"allowedSurfaces":  []string{"rest_api"},
			"attributionClass": "service_account",
		})),
		"UpdateAPIKey": server.Client().Patch("/api/v1/api-keys/"+key.Id, withLegacyAccess(map[string]any{})),
		"CreateServiceAccount": server.Client().Post("/api/v1/service-accounts", withLegacyAccess(map[string]any{
			"name": "builder",
		})),
		"UpdateServiceAccount": server.Client().Patch("/api/v1/service-accounts/"+account.ServiceAccount.Id,
			withLegacyAccess(map[string]any{})),
	} {
		resp := request.WithBearerToken(adminToken).ExpectStatus(http.StatusBadRequest).Send(t)
		var refused api.Error
		resp.Unmarshal(t, &refused)
		assert.Equal(t, "workspaceAccess was removed in v3.0; send role and namespaceGrants", refused.Message, name)
	}

	resp := server.Client().Get("/api/v1/users/" + user.Id).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var stored api.UserResponse
	resp.Unmarshal(t, &stored)
	assert.Nil(t, stored.User.Role)
	resp = server.Client().Get("/api/v1/api-keys/" + key.Id).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var storedKey api.APIKeyResponse
	resp.Unmarshal(t, &storedKey)
	assert.Nil(t, storedKey.ApiKey.Role)
}
