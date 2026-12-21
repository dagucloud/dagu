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
// grants on namespaces: viewer limited to no workspace, plus the grants.
func newNamespaceUserRequest(username string, grants ...api.NamespaceGrant) api.CreateUserRequest {
	return api.CreateUserRequest{
		Username:        username,
		Password:        "testpass123",
		Role:            api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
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

	// A change of role and workspace access that leaves the grants out keeps
	// them, so it may leave the user no server-wide role.
	viewer := api.UserRoleViewer
	server.Client().Patch("/api/v1/users/"+created.Id, api.UpdateUserRequest{
		Role:            &viewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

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

// While namespaces are off, /users takes and returns what it did before
// namespaces: grants in a request are ignored and none are returned.
func TestUsers_NamespaceGrantsWhileOff(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)

	grants := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleDeveloper}}
	created := createUser(t, server, adminToken, api.CreateUserRequest{
		Username:        "dave",
		Password:        "testpass123",
		Role:            api.UserRoleDeveloper,
		NamespaceGrants: &grants,
	})
	assert.Nil(t, created.NamespaceGrants)
	assert.Equal(t, api.UserRoleDeveloper, created.Role)

	resp := server.Client().Patch("/api/v1/users/"+created.Id, api.UpdateUserRequest{NamespaceGrants: &grants}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.UserResponse
	resp.Unmarshal(t, &updated)
	assert.Nil(t, updated.User.NamespaceGrants)

	resp = server.Client().Get("/api/v1/users").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var list api.UsersListResponse
	resp.Unmarshal(t, &list)
	for _, user := range list.Users {
		assert.Nil(t, user.NamespaceGrants, user.Username)
	}
}
