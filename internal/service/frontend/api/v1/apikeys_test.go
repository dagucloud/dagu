// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/oapi-codegen/nullable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// getAdminToken authenticates as admin and returns the JWT token
func getAdminToken(t *testing.T, server test.Server) string {
	t.Helper()
	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	var loginResult api.LoginResponse
	resp.Unmarshal(t, &loginResult)
	require.NotEmpty(t, loginResult.Token)
	return loginResult.Token
}

func setupBuiltinAuthServer(t *testing.T, configMutators ...func(*config.Config)) test.Server {
	t.Helper()
	return setupBuiltinAuthServerWith(t, test.WithConfigMutator(func(cfg *config.Config) {
		for _, mutate := range configMutators {
			mutate(cfg)
		}
	}))
}

// setupBuiltinAuthServerWith is setupBuiltinAuthServer with opts also applied
// to the test server.
func setupBuiltinAuthServerWith(t *testing.T, opts ...test.HelperOption) test.Server {
	t.Helper()
	server := test.SetupServer(t, append([]test.HelperOption{
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		}),
		test.WithServerOptions(frontend.WithLicenseManager(defaultTestLicenseManager())),
	}, opts...)...)

	// Create admin via setup endpoint
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	return server
}

func setupBuiltinAuthCommunityServer(t *testing.T) test.Server {
	t.Helper()
	return setupBuiltinAuthTestServer(t)
}

func setupBuiltinAuthExpiredLicenseServer(t *testing.T) test.Server {
	t.Helper()
	return setupBuiltinAuthTestServer(t, frontend.WithLicenseManager(license.NewExpiredTestManager()))
}

func setupBuiltinAuthTestServer(t *testing.T, opts ...frontend.ServerOption) test.Server {
	t.Helper()
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		}),
		test.WithServerOptions(opts...),
	)

	// Create admin via setup endpoint
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	return server
}

func newCreateAPIKeyRequest(name string, role api.UserRole) api.CreateAPIKeyRequest {
	return api.CreateAPIKeyRequest{
		Name: name,
		Role: role,
		AllowedSurfaces: []api.CreateAPIKeyRequestAllowedSurfaces{
			api.CreateAPIKeyRequestAllowedSurfacesRestApi,
			api.CreateAPIKeyRequestAllowedSurfacesMcp,
		},
		AttributionClass: api.CreateAPIKeyRequestAttributionClassServiceAccount,
	}
}

func createAPIKeyForRole(t *testing.T, server test.Server, adminToken, name string, role api.UserRole) string {
	t.Helper()

	resp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest(name, role)).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)

	var result api.CreateAPIKeyResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.Key)
	return result.Key
}

// TestAPIKeys_ListEmpty tests listing API keys when none exist
func TestAPIKeys_ListEmpty(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	resp := server.Client().Get("/api/v1/api-keys").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	var result api.APIKeysListResponse
	resp.Unmarshal(t, &result)
	assert.Empty(t, result.ApiKeys, "expected no API keys")
}

// TestAPIKeys_RequiresAuth tests that API key endpoints require authentication
func TestAPIKeys_RequiresAuth(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)

	// Without auth - should fail
	server.Client().Get("/api/v1/api-keys").
		ExpectStatus(http.StatusUnauthorized).Send(t)

	server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("test-key", api.UserRoleViewer)).
		ExpectStatus(http.StatusUnauthorized).Send(t)
}

// TestAPIKeys_RequiresAdmin tests that non-admin users cannot access API key endpoints
func TestAPIKeys_RequiresAdmin(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)

	// Create a non-admin user
	server.Client().Post("/api/v1/users", api.CreateUserRequest{
		Username: "viewer-user",
		Password: "viewerpass1",
		Role:     api.UserRoleViewer,
	}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)

	// Login as viewer
	viewerResp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "viewer-user",
		Password: "viewerpass1",
	}).ExpectStatus(http.StatusOK).Send(t)

	var viewerLogin api.LoginResponse
	viewerResp.Unmarshal(t, &viewerLogin)

	// Viewer should get forbidden
	server.Client().Get("/api/v1/api-keys").
		WithBearerToken(viewerLogin.Token).
		ExpectStatus(http.StatusForbidden).Send(t)

	server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("test-key", api.UserRoleViewer)).
		WithBearerToken(viewerLogin.Token).ExpectStatus(http.StatusForbidden).Send(t)
}

// TestAPIKeys_CRUD tests the full CRUD lifecycle of API keys
func TestAPIKeys_CRUD(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create an API key
	description := "Test API key description"
	createRequest := newCreateAPIKeyRequest("my-test-key", api.UserRoleManager)
	createRequest.Description = &description
	createResp := server.Client().Post("/api/v1/api-keys", createRequest).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var createResult api.CreateAPIKeyResponse
	createResp.Unmarshal(t, &createResult)

	assert.NotEmpty(t, createResult.Key, "expected full key to be returned")
	assert.NotEmpty(t, createResult.ApiKey.Id, "expected API key ID")
	assert.Equal(t, "my-test-key", createResult.ApiKey.Name)
	assert.Equal(t, api.UserRoleManager, createResult.ApiKey.Role)
	require.NotNil(t, createResult.ApiKey.Description)
	assert.Equal(t, "Test API key description", *createResult.ApiKey.Description)
	assert.NotEmpty(t, createResult.ApiKey.KeyPrefix, "expected key prefix")

	keyID := createResult.ApiKey.Id
	fullKey := createResult.Key

	// List API keys
	listResp := server.Client().Get("/api/v1/api-keys").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	var listResult api.APIKeysListResponse
	listResp.Unmarshal(t, &listResult)
	assert.Len(t, listResult.ApiKeys, 1)
	assert.Equal(t, "my-test-key", listResult.ApiKeys[0].Name)

	// Get specific API key
	getResp := server.Client().Get("/api/v1/api-keys/" + keyID).
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	var getResult api.APIKeyResponse
	getResp.Unmarshal(t, &getResult)
	assert.Equal(t, keyID, getResult.ApiKey.Id)
	assert.Equal(t, "my-test-key", getResult.ApiKey.Name)

	// Update API key
	newName := "updated-key-name"
	newDesc := "Updated description"
	newRole := api.UserRoleAdmin
	updateResp := server.Client().Patch("/api/v1/api-keys/"+keyID, api.UpdateAPIKeyRequest{
		Name:        &newName,
		Description: &newDesc,
		Role:        &newRole,
	}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)

	var updateResult api.APIKeyResponse
	updateResp.Unmarshal(t, &updateResult)
	assert.Equal(t, "updated-key-name", updateResult.ApiKey.Name)
	require.NotNil(t, updateResult.ApiKey.Description)
	assert.Equal(t, "Updated description", *updateResult.ApiKey.Description)
	assert.Equal(t, api.UserRoleAdmin, updateResult.ApiKey.Role)

	// Verify the key still works after update
	server.Client().Get("/api/v1/dag-runs").
		WithBearerToken(fullKey).
		ExpectStatus(http.StatusOK).Send(t)

	// Delete API key
	server.Client().Delete("/api/v1/api-keys/" + keyID).
		WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)

	// Verify it's deleted
	server.Client().Get("/api/v1/api-keys/" + keyID).
		WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).Send(t)

	// Verify key no longer works
	server.Client().Get("/api/v1/dag-runs").
		WithBearerToken(fullKey).
		ExpectStatus(http.StatusUnauthorized).Send(t)
}

// A service-account key created through /api-keys gets an account, which a
// change of the key's access changes and its delete keeps. Its attribution
// class cannot change.
func TestAPIKeys_ServiceAccount(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)
	accounts := persisfile.NewServerStores(server.Config).ServiceAccountStore()
	ctx := context.Background()

	request := newCreateAPIKeyRequest("ci-1", api.UserRoleViewer)
	accountName := "ci-bot"
	request.ServiceAccountName = &accountName
	var created api.CreateAPIKeyResponse
	server.Client().Post("/api/v1/api-keys", request).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	require.NotNil(t, created.ApiKey.ServiceAccountId)
	accountID := *created.ApiKey.ServiceAccountId
	account, err := accounts.GetByID(ctx, accountID)
	require.NoError(t, err)
	assert.Equal(t, "ci-bot", account.Name)
	assert.Equal(t, auth.RoleViewer, account.Role)

	role := api.UserRoleAdmin
	var updated api.APIKeyResponse
	server.Client().Patch("/api/v1/api-keys/"+created.ApiKey.Id, api.UpdateAPIKeyRequest{Role: &role}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	assert.Equal(t, api.UserRoleAdmin, updated.ApiKey.Role)
	account, err = accounts.GetByID(ctx, accountID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, account.Role)
	keys, err := persisfile.NewServerStores(server.Config).APIKeyStore()
	require.NoError(t, err)
	stored, err := keys.GetByID(ctx, created.ApiKey.Id)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, stored.Role, "the key keeps a copy of its account's access")

	userOwned := api.UpdateAPIKeyRequestAttributionClassUserOwned
	server.Client().Patch("/api/v1/api-keys/"+created.ApiKey.Id, api.UpdateAPIKeyRequest{AttributionClass: &userOwned}).
		WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)

	server.Client().Delete("/api/v1/api-keys/" + created.ApiKey.Id).
		WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
	_, err = accounts.GetByID(ctx, accountID)
	assert.NoError(t, err, "deleting the last key keeps the account")
}

// TestAPIKeys_CreateDuplicate tests that creating duplicate API keys fails
func TestAPIKeys_CreateDuplicate(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create first key
	server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("duplicate-key", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	// Try to create duplicate
	server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("duplicate-key", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusConflict).Send(t)
}

func TestAPIKeys_CreateCommunityLimit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthCommunityServer(t)
	token := getAdminToken(t, server)

	for _, name := range []string{"community-key-1", "community-key-2"} {
		server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest(name, api.UserRoleViewer)).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}

	resp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("community-key-3", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusForbidden).Send(t)

	var errResp api.Error
	resp.Unmarshal(t, &errResp)
	assert.Equal(t, api.ErrorCodeForbidden, errResp.Code)
	assert.Contains(t, errResp.Message, "Community edition supports up to 2 API keys")

	listResp := server.Client().Get("/api/v1/api-keys").
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	var listResult api.APIKeysListResponse
	listResp.Unmarshal(t, &listResult)
	assert.Len(t, listResult.ApiKeys, 2)
}

// An owner record that cannot be read leaves only that owner's keys
// without effectiveAccess, as their requests fail; other keys still list
// with theirs, and the community key limit still counts every key.
func TestAPIKeys_UnreadableOwner(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthCommunityServer(t)
	login := server.Client().Post("/api/v1/auth/login", api.LoginRequest{Username: "admin", Password: "adminpass"}).
		ExpectStatus(http.StatusOK).Send(t)
	var admin api.LoginResponse
	login.Unmarshal(t, &admin)
	users, err := persisfile.NewServerStores(server.Config).UserStore()
	require.NoError(t, err)
	bob := auth.NewUser("bob", "unused-password-hash", auth.RoleOperator)
	require.NoError(t, users.Create(context.Background(), bob))
	ownedBy := func(name, ownerID string) api.CreateAPIKeyRequest {
		request := newCreateAPIKeyRequest(name, api.UserRoleDeveloper)
		request.AttributionClass = api.CreateAPIKeyRequestAttributionClassUserOwned
		request.OwnerUserId = &ownerID
		return request
	}
	createAPIKey(t, server, admin.Token, ownedBy("bob-key", bob.ID))
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.UsersDir, bob.ID+".json"), []byte("{"), 0o600))

	createAPIKey(t, server, admin.Token, ownedBy("admin-key", admin.User.Id))
	server.Client().Post("/api/v1/api-keys", ownedBy("third-key", admin.User.Id)).
		WithBearerToken(admin.Token).ExpectStatus(http.StatusForbidden).Send(t)

	var list api.APIKeysListResponse
	server.Client().Get("/api/v1/api-keys").WithBearerToken(admin.Token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &list)
	effective := map[string]*api.APIKeyAccess{}
	for _, key := range list.ApiKeys {
		effective[key.Name] = key.EffectiveAccess
	}
	require.Len(t, effective, 2)
	assert.Nil(t, effective["bob-key"])
	require.NotNil(t, effective["admin-key"])
	assert.Equal(t, api.UserRoleDeveloper, effective["admin-key"].Role)
}

func TestAPIKeys_CreateExpiredLicenseUsesCommunityLimit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthExpiredLicenseServer(t)
	token := getAdminToken(t, server)

	for _, name := range []string{"expired-key-1", "expired-key-2"} {
		server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest(name, api.UserRoleViewer)).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}

	server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("expired-key-3", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusForbidden).Send(t)
}

func TestAPIKeys_CreateFreePlanUsesCommunityLimit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthTestServer(t, frontend.WithLicenseManager(license.NewFreeTestManager()))
	token := getAdminToken(t, server)

	for _, name := range []string{"free-key-1", "free-key-2"} {
		server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest(name, api.UserRoleViewer)).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}

	resp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("free-key-3", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusForbidden).Send(t)

	var errResp api.Error
	resp.Unmarshal(t, &errResp)
	assert.Equal(t, "The Free plan supports up to 2 API keys. Team and Pro remove the limit.", errResp.Message)
}

func TestAPIKeys_CreateLicensedAllowsMoreThanCommunityLimit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	for _, name := range []string{"licensed-key-1", "licensed-key-2", "licensed-key-3"} {
		server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest(name, api.UserRoleViewer)).
			WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	}
}

// TestAPIKeys_GetNotFound tests getting a non-existent API key
func TestAPIKeys_GetNotFound(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	server.Client().Get("/api/v1/api-keys/non-existent-id").
		WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).Send(t)
}

// TestAPIKeys_UpdateNotFound tests updating a non-existent API key
func TestAPIKeys_UpdateNotFound(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	newName := "new-name"
	server.Client().Patch("/api/v1/api-keys/non-existent-id", api.UpdateAPIKeyRequest{
		Name: &newName,
	}).WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
}

// TestAPIKeys_DeleteNotFound tests deleting a non-existent API key
func TestAPIKeys_DeleteNotFound(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	server.Client().Delete("/api/v1/api-keys/non-existent-id").
		WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).Send(t)
}

// TestAPIKeys_AuthenticateWithAPIKey tests that API keys can be used for authentication
func TestAPIKeys_AuthenticateWithAPIKey(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create an API key with manager role
	createResp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("auth-test-key", api.UserRoleManager)).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var createResult api.CreateAPIKeyResponse
	createResp.Unmarshal(t, &createResult)

	apiKey := createResult.Key

	// Use the API key for authentication
	server.Client().Get("/api/v1/dag-runs").
		WithBearerToken(apiKey).
		ExpectStatus(http.StatusOK).Send(t)

	// API key should work for DAG operations
	spec := `
steps:
  - name: test
    run: echo hello
`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "api_key_auth_test",
		Spec: &spec,
	}).WithBearerToken(apiKey).ExpectStatus(http.StatusCreated).Send(t)
}

// TestAPIKeys_RoleEnforcement tests that API key roles are enforced
func TestAPIKeys_RoleEnforcement(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create an API key with viewer role
	createResp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("viewer-key", api.UserRoleViewer)).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var createResult api.CreateAPIKeyResponse
	createResp.Unmarshal(t, &createResult)

	viewerKey := createResult.Key

	// Viewer key should be able to read
	server.Client().Get("/api/v1/dag-runs").
		WithBearerToken(viewerKey).
		ExpectStatus(http.StatusOK).Send(t)

	// Viewer key should NOT be able to write
	spec := `
steps:
  - name: test
    run: echo hello
`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "viewer_test_dag",
		Spec: &spec,
	}).WithBearerToken(viewerKey).ExpectStatus(http.StatusForbidden).Send(t)

	// Viewer key should NOT be able to access API key management
	server.Client().Get("/api/v1/api-keys").
		WithBearerToken(viewerKey).
		ExpectStatus(http.StatusForbidden).Send(t)
}

// TestAPIKeys_InvalidRole tests creating an API key with an invalid role
func TestAPIKeys_InvalidRole(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// The schema validation should catch this at the server level
	// We're using a valid role type but testing the handler's validation
	server.Client().Post("/api/v1/api-keys", map[string]any{
		"name":             "invalid-role-key",
		"role":             "superadmin", // invalid role
		"allowedSurfaces":  []string{"rest_api", "mcp"},
		"attributionClass": "service_account",
	}).WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
}

// TestAPIKeys_PartialUpdate tests partial updates to API keys
func TestAPIKeys_PartialUpdate(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create an API key
	description := "Original description"
	createRequest := newCreateAPIKeyRequest("partial-update-key", api.UserRoleViewer)
	createRequest.Description = &description
	createResp := server.Client().Post("/api/v1/api-keys", createRequest).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var createResult api.CreateAPIKeyResponse
	createResp.Unmarshal(t, &createResult)
	keyID := createResult.ApiKey.Id

	// Update only the name
	newName := "updated-name"
	updateResp := server.Client().Patch("/api/v1/api-keys/"+keyID, api.UpdateAPIKeyRequest{
		Name: &newName,
	}).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)

	var updateResult api.APIKeyResponse
	updateResp.Unmarshal(t, &updateResult)

	// Name should be updated
	assert.Equal(t, "updated-name", updateResult.ApiKey.Name)
	// Description and role should remain unchanged
	require.NotNil(t, updateResult.ApiKey.Description)
	assert.Equal(t, "Original description", *updateResult.ApiKey.Description)
	assert.Equal(t, api.UserRoleViewer, updateResult.ApiKey.Role)
}

// TestAPIKeys_LastUsedAtUpdated tests that the last_used_at timestamp is updated when API key is used
func TestAPIKeys_LastUsedAtUpdated(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	token := getAdminToken(t, server)

	// Create an API key
	createResp := server.Client().Post("/api/v1/api-keys", newCreateAPIKeyRequest("lastused-test-key", api.UserRoleManager)).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var createResult api.CreateAPIKeyResponse
	createResp.Unmarshal(t, &createResult)

	keyID := createResult.ApiKey.Id
	apiKey := createResult.Key

	// Verify last_used_at is nil initially
	getResp := server.Client().Get("/api/v1/api-keys/" + keyID).
		WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)

	var getResult api.APIKeyResponse
	getResp.Unmarshal(t, &getResult)
	assert.Nil(t, getResult.ApiKey.LastUsedAt, "last_used_at should be nil initially")

	// Use the API key to make a request
	server.Client().Get("/api/v1/dag-runs").
		WithBearerToken(apiKey).
		ExpectStatus(http.StatusOK).Send(t)

	// Wait for async update to complete
	require.Eventually(t, func() bool {
		resp := server.Client().Get("/api/v1/api-keys/" + keyID).
			WithBearerToken(token).
			ExpectStatus(http.StatusOK).Send(t)
		var result api.APIKeyResponse
		resp.Unmarshal(t, &result)
		return result.ApiKey.LastUsedAt != nil
	}, 5*time.Second, 50*time.Millisecond, "last_used_at should be populated after API key usage")
}

// A key works until its expiresAt and is listed with it. Set to a past time,
// the key answers as an unknown key does, status and body, and stays listed
// as expired; null removes the expiry and the key works again. A create with
// a past time answers 400, and each update's audit entry records the expiry.
// No answer but the create and no entry holds the secret.
func TestAPIKeys_Expiry(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true })
	admin := getAdminToken(t, server)
	past := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	future := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	request := newCreateAPIKeyRequest("expiring", api.UserRoleViewer)
	request.ExpiresAt = &past
	server.Client().Post("/api/v1/api-keys", request).WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	request.ExpiresAt = &future
	created := createAPIKey(t, server, admin, request)
	require.NotNil(t, created.ApiKey.ExpiresAt)
	assert.True(t, future.Equal(*created.ApiKey.ExpiresAt))
	assert.Equal(t, false, valueOf(created.ApiKey.Expired))
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(created.Key).ExpectStatus(http.StatusOK).Send(t)

	keyPath := "/api/v1/api-keys/" + created.ApiKey.Id
	expiring := server.Client().Patch(keyPath, api.UpdateAPIKeyRequest{ExpiresAt: nullable.NewNullableWithValue(past)}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	expired := server.Client().Get("/api/v1/dag-runs").WithBearerToken(created.Key).ExpectStatus(http.StatusUnauthorized).Send(t)
	unknown := server.Client().Get("/api/v1/dag-runs").WithBearerToken("dagu_unknownKey").ExpectStatus(http.StatusUnauthorized).Send(t)
	assert.Equal(t, unknown.Body, expired.Body)
	var list api.APIKeysListResponse
	listed := server.Client().Get("/api/v1/api-keys").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	listed.Unmarshal(t, &list)
	require.Len(t, list.ApiKeys, 1)
	assert.Equal(t, true, valueOf(list.ApiKeys[0].Expired))

	server.Client().Patch(keyPath, api.UpdateAPIKeyRequest{ExpiresAt: nullable.NewNullNullable[time.Time]()}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	var got api.APIKeyResponse
	server.Client().Get(keyPath).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &got)
	assert.Nil(t, got.ApiKey.ExpiresAt)
	assert.Equal(t, false, valueOf(got.ApiKey.Expired))
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(created.Key).ExpectStatus(http.StatusOK).Send(t)

	var logs api.AuditLogsResponse
	audited := server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	audited.Unmarshal(t, &logs)
	var expiries []any
	for _, entry := range logs.Entries {
		if entry.Action != "api_key_update" {
			continue
		}
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		expiry, ok := details["expires_at"]
		require.True(t, ok, *entry.Details)
		expiries = append(expiries, expiry)
	}
	assert.ElementsMatch(t, []any{past.Format(time.RFC3339), nil}, expiries)
	for _, body := range []string{expiring.Body, listed.Body, audited.Body} {
		assert.NotContains(t, body, created.Key)
	}
}
