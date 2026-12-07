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
// grants on projects: viewer limited to no workspace, plus the grants.
func newProjectUserRequest(username string, grants ...api.ProjectGrant) api.CreateUserRequest {
	return api.CreateUserRequest{
		Username:        username,
		Password:        "testpass123",
		Role:            api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		ProjectGrants:   &grants,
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

// While projects are off, /users takes and returns what it did before
// projects: grants in a request are ignored and none are returned.
func TestUsers_ProjectGrantsWhileOff(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)

	grants := api.ProjectGrants{{Project: "payments", Role: api.UserRoleDeveloper}}
	created := createUser(t, server, adminToken, api.CreateUserRequest{
		Username:      "dave",
		Password:      "testpass123",
		Role:          api.UserRoleDeveloper,
		ProjectGrants: &grants,
	})
	assert.Nil(t, created.ProjectGrants)
	assert.Equal(t, api.UserRoleDeveloper, created.Role)

	resp := server.Client().Patch("/api/v1/users/"+created.Id, api.UpdateUserRequest{ProjectGrants: &grants}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var updated api.UserResponse
	resp.Unmarshal(t, &updated)
	assert.Nil(t, updated.User.ProjectGrants)

	resp = server.Client().Get("/api/v1/users").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var list api.UsersListResponse
	resp.Unmarshal(t, &list)
	for _, user := range list.Users {
		assert.Nil(t, user.ProjectGrants, user.Username)
	}
}
