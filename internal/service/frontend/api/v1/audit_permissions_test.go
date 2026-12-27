// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// setupAuditTestServer creates a test server with audit enabled but NO license
// manager so it can be used to verify license gating.
func setupAuditTestServer(t *testing.T) test.Server {
	t.Helper()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Server.Auth.Mode = config.AuthModeBuiltin
		cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
		cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		cfg.Server.Audit.Enabled = true
	}))
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)
	return server
}

func TestAudit_RequiresManagerOrAbove(t *testing.T) {
	t.Parallel()
	server := setupLicensedAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)

	// Create users for each role below manager.
	for _, u := range []struct {
		username string
		password string
		role     api.UserRole
	}{
		{"manager-user", "manager1", api.UserRoleManager},
		{"developer-user", "developer1", api.UserRoleDeveloper},
		{"operator-user", "operator1", api.UserRoleOperator},
		{"viewer-user", "viewerpass1", api.UserRoleViewer},
	} {
		server.Client().Post("/api/v1/users", api.CreateUserRequest{
			Username: u.username,
			Password: u.password,
			Role:     new(u.role),
		}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	}

	login := func(username, password string) string {
		resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
			Username: username,
			Password: password,
		}).ExpectStatus(http.StatusOK).Send(t)
		var result api.LoginResponse
		resp.Unmarshal(t, &result)
		return result.Token
	}

	managerToken := login("manager-user", "manager1")
	developerToken := login("developer-user", "developer1")
	operatorToken := login("operator-user", "operator1")
	viewerToken := login("viewer-user", "viewerpass1")

	// Manager can access audit endpoint.
	server.Client().Get("/api/v1/audit").
		WithBearerToken(managerToken).
		ExpectStatus(http.StatusOK).Send(t)

	// Developer, operator, and viewer are forbidden.
	server.Client().Get("/api/v1/audit").
		WithBearerToken(developerToken).
		ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Get("/api/v1/audit").
		WithBearerToken(operatorToken).
		ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Get("/api/v1/audit").
		WithBearerToken(viewerToken).
		ExpectStatus(http.StatusForbidden).Send(t)
}

// setupLicensedAuditTestServer creates a test server with audit enabled and a
// license manager that has both "audit" and "rbac" features (via setupWebhookTestServer defaults).
func setupLicensedAuditTestServer(t *testing.T) test.Server {
	t.Helper()
	return setupWebhookTestServer(t, func(cfg *config.Config) {
		cfg.Server.Audit.Enabled = true
	})
}

func TestAudit_RequiresLicense(t *testing.T) {
	t.Parallel()
	// Server with audit enabled but NO license manager — community mode.
	server := setupAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)

	server.Client().Get("/api/v1/audit").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusForbidden).Send(t)
}

// TestCommunityMode_ListUsersAndResetPassword verifies that community-mode admins
// can list users and reset passwords without an RBAC license.
func TestCommunityMode_ListUsersAndResetPassword(t *testing.T) {
	t.Parallel()
	// Community mode: no license manager.
	server := setupAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)

	// ListUsers should succeed (no RBAC license required).
	resp := server.Client().Get("/api/v1/users").
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).Send(t)

	var listResult api.UsersListResponse
	resp.Unmarshal(t, &listResult)
	require.NotEmpty(t, listResult.Users, "should have at least the admin user")

	// ResetUserPassword should succeed (no RBAC license required).
	adminUserID := listResult.Users[0].Id
	const newAdminPass = "newadminpass1"
	server.Client().Post("/api/v1/users/"+adminUserID+"/reset-password", api.ResetPasswordRequest{
		NewPassword: newAdminPass,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)

	// Re-authenticate with the new password — the old token is invalidated.
	resp = server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: newAdminPass,
	}).ExpectStatus(http.StatusOK).Send(t)
	var newLoginResult api.LoginResponse
	resp.Unmarshal(t, &newLoginResult)
	require.NotEmpty(t, newLoginResult.Token)
}

// A server without a license adds, edits, and deletes any number of users,
// all of them admins: another role or a limit on access needs the license.
func TestCommunityMode_ManageAdminUsers(t *testing.T) {
	t.Parallel()
	server := setupAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)

	var created api.UserResponse
	server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username: "alice",
		Password: "password123",
		Role:     new(api.UserRoleAdmin),
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	userPath := "/api/v1/users/" + created.User.Id

	opsViewer := &api.NamespaceGrants{{Namespace: "ops", Role: api.UserRoleViewer}}
	for _, request := range []api.CreateUserRequest{
		{Username: "bob", Password: "password123", Role: new(api.UserRoleViewer)},
		{Username: "bob", Password: "password123"},
		{Username: "bob", Password: "password123", Role: new(api.UserRoleAdmin), NamespaceGrants: opsViewer},
	} {
		server.Client().Post("/api/v1/users", request).
			WithBearerToken(adminToken).ExpectStatus(http.StatusForbidden).Send(t)
	}
	// Access that is not admin everywhere, including a grant that keeps the
	// role, is refused.
	operator := api.UserRoleOperator
	for _, request := range []api.UpdateUserRequest{
		{Role: &operator},
		{ClearRole: new(true)},
		{NamespaceGrants: opsViewer},
	} {
		server.Client().Patch(userPath, request).
			WithBearerToken(adminToken).ExpectStatus(http.StatusForbidden).Send(t)
	}

	username, disabled := "alice-renamed", true
	server.Client().Patch(userPath, api.UpdateUserRequest{Username: &username, IsDisabled: &disabled}).
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Delete(userPath).
		WithBearerToken(adminToken).ExpectStatus(http.StatusNoContent).Send(t)
}

// An admin API key cannot delete the only admin user, which would leave the
// server with no user and reopen first-run setup.
func TestDeleteLastAdmin(t *testing.T) {
	t.Parallel()
	server := setupAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)
	key := createAPIKeyForRole(t, server, adminToken, "automation", api.UserRoleAdmin)

	var list api.UsersListResponse
	server.Client().Get("/api/v1/users").
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &list)
	require.Len(t, list.Users, 1)

	var refused api.Error
	server.Client().Delete("/api/v1/users/"+list.Users[0].Id).
		WithBearerToken(key).ExpectStatus(http.StatusForbidden).Send(t).Unmarshal(t, &refused)
	require.Equal(t, "At least one enabled admin must remain", refused.Message)
}

// A failed sign-in is recorded as failed, and the server masks the values
// of the secrets it stores, one created after it started included.
func TestFailedSignInIsMaskedAndFailed(t *testing.T) {
	t.Parallel()
	server := setupLicensedAuditTestServer(t)
	adminToken := getWebhookAdminToken(t, server)
	value := "typed-into-the-username-box"
	server.Client().Post("/api/v1/secrets", api.CreateSecretRequest{
		Ref:          "prod/db-password",
		ProviderType: api.CreateSecretRequestProviderTypeDaguManaged,
		Value:        &value,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	server.Client().Post("/api/v1/auth/login", api.LoginRequest{Username: value, Password: "wrong"}).
		ExpectStatus(http.StatusUnauthorized).Send(t)

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=user&action=login_failed").
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	require.Len(t, logs.Entries, 1)
	require.Equal(t, masking.DefaultMaskString, logs.Entries[0].Username)
	require.NotNil(t, logs.Entries[0].Result)
	require.Equal(t, "failed", *logs.Entries[0].Result)
}
