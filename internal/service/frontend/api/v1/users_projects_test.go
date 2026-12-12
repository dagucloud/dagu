// Copyright (C) 2026 Yota Hamada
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

// newProjectUserRequest returns a request for a user whose only roles are
// grants on projects: no server-wide role, and the grants.
func newProjectUserRequest(username string, grants ...api.ProjectGrant) api.CreateUserRequest {
	return api.CreateUserRequest{
		Username:      username,
		Password:      "testpass123",
		ProjectGrants: &grants,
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

func projectRoles(t *testing.T, server test.Server, token string) map[string]api.UserRole {
	t.Helper()
	resp := server.Client().Get("/api/v1/projects").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).
		Send(t)
	var result api.ProjectListResponse
	resp.Unmarshal(t, &result)
	roles := make(map[string]api.UserRole, len(result.Projects))
	for _, project := range result.Projects {
		roles[project.Name] = project.Role
	}
	return roles
}

// An admin grants a user roles in single projects; the user then sees only
// those projects, with the granted roles.
func TestUsers_ProjectGrants(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServer(t, "payments", "infra")
	adminToken := getAdminToken(t, server)

	created := createUser(t, server, adminToken, newProjectUserRequest("alice",
		api.ProjectGrant{Project: "Payments", Role: api.UserRoleDeveloper}))
	assert.Nil(t, created.Role)
	require.NotNil(t, created.ProjectGrants)
	assert.Equal(t, api.ProjectGrants{{Project: "payments", Role: api.UserRoleDeveloper}}, *created.ProjectGrants)

	userToken := loginAndGetToken(t, server, "alice", "testpass123")
	assert.Equal(t, map[string]api.UserRole{"payments": api.UserRoleDeveloper}, projectRoles(t, server, userToken))

	grants := api.ProjectGrants{{Project: "infra", Role: api.UserRoleOperator}}
	resp := server.Client().Patch("/api/v1/users/"+created.Id, api.UpdateUserRequest{ProjectGrants: &grants}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.UserResponse
	resp.Unmarshal(t, &updated)
	require.NotNil(t, updated.User.ProjectGrants)
	assert.Equal(t, grants, *updated.User.ProjectGrants)

	resp = server.Client().Get("/api/v1/users/" + created.Id).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var read api.UserResponse
	resp.Unmarshal(t, &read)
	require.NotNil(t, read.User.ProjectGrants)
	assert.Equal(t, grants, *read.User.ProjectGrants)
	assert.Equal(t, map[string]api.UserRole{"infra": api.UserRoleOperator}, projectRoles(t, server, userToken))

	refused := []struct {
		name    string
		request api.CreateUserRequest
	}{
		{"MissingProject", newProjectUserRequest("bob", api.ProjectGrant{Project: "missing", Role: api.UserRoleViewer})},
		{"AdminGrant", newProjectUserRequest("carol", api.ProjectGrant{Project: "payments", Role: api.UserRoleAdmin})},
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
// role out. workspaceAccess, which v3.0 removed, is ignored as any unknown
// field is, so it grants nothing.
func TestUsers_ServerWideRole(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServer(t, "payments")
	adminToken := getAdminToken(t, server)

	created := createUser(t, server, adminToken, api.CreateUserRequest{
		Username: "alice",
		Password: "testpass123",
		Role:     new(api.UserRoleOperator),
	})
	require.NotNil(t, created.Role)
	assert.Equal(t, api.UserRoleOperator, *created.Role)

	grants := api.ProjectGrants{{Project: "payments", Role: api.UserRoleDeveloper}}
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

	updated := update(api.UpdateUserRequest{ClearRole: new(true), ProjectGrants: &grants}, http.StatusOK)
	assert.Nil(t, updated.Role)
	require.NotNil(t, updated.ProjectGrants)
	assert.Equal(t, grants, *updated.ProjectGrants)
	userToken := loginAndGetToken(t, server, "alice", "testpass123")
	assert.Equal(t, map[string]api.UserRole{"payments": api.UserRoleDeveloper}, projectRoles(t, server, userToken))

	// Setting a role again makes it server-wide and keeps the grants.
	updated = update(api.UpdateUserRequest{Role: new(api.UserRoleViewer)}, http.StatusOK)
	require.NotNil(t, updated.Role)
	assert.Equal(t, api.UserRoleViewer, *updated.Role)
	require.NotNil(t, updated.ProjectGrants)
	assert.Equal(t, grants, *updated.ProjectGrants)

	resp := server.Client().Post("/api/v1/users", map[string]any{
		"username":        "bob",
		"password":        "testpass123",
		"workspaceAccess": map[string]any{"all": true, "grants": []any{}},
		"projectGrants":   grants,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	var bob api.UserResponse
	resp.Unmarshal(t, &bob)
	assert.Nil(t, bob.User.Role)

	server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username: "carol",
		Password: "testpass123",
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusBadRequest).Send(t)
}
