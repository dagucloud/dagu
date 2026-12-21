// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const serviceAccountsPath = "/api/v1/service-accounts"

func createServiceAccount(t *testing.T, server test.Server, token string, request api.CreateServiceAccountRequest) api.ServiceAccount {
	t.Helper()
	var created api.ServiceAccountResponse
	server.Client().Post(serviceAccountsPath, request).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	return created.ServiceAccount
}

func listServiceAccounts(t *testing.T, server test.Server, token string) []api.ServiceAccount {
	t.Helper()
	var list api.ServiceAccountsListResponse
	server.Client().Get(serviceAccountsPath).WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &list)
	return list.ServiceAccounts
}

// createAccountKey creates a key through /api-keys, which gives it an
// account named accountName.
func createAccountKey(t *testing.T, server test.Server, token, keyName, accountName string) api.CreateAPIKeyResponse {
	t.Helper()
	request := newCreateAPIKeyRequest(keyName, api.UserRoleOperator)
	request.ServiceAccountName = &accountName
	created := createAPIKey(t, server, token, request)
	require.NotNil(t, created.ApiKey.ServiceAccountId)
	return created
}

// An admin creates, reads, changes, disables, enables, and deletes an
// account. The account's keys follow it, and its delete removes them.
func TestServiceAccounts_Lifecycle(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	admin := getAdminToken(t, server)

	description := "Runs CI"
	created := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{
		Name: " ci-bot ", Role: api.UserRoleOperator, Description: &description,
	})
	assert.Equal(t, "ci-bot", created.Name)
	assert.Equal(t, api.UserRoleOperator, created.Role)
	assert.True(t, created.WorkspaceAccess.All)
	assert.False(t, created.Disabled)
	assert.Zero(t, created.KeyCount)
	assert.Equal(t, "Runs CI", *created.Description)

	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "CI-BOT", Role: api.UserRoleViewer}).
		WithBearerToken(admin).ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "  ", Role: api.UserRoleViewer}).
		WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "bad", Role: "root"}).
		WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	long := strings.Repeat("d", 501)
	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "long", Role: api.UserRoleViewer, Description: &long}).
		WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	server.Client().Patch(serviceAccountsPath+"/"+created.Id, api.UpdateServiceAccountRequest{Description: &long}).
		WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)

	key := createAccountKey(t, server, admin, "deploy-1", "deploy")
	accountPath := serviceAccountsPath + "/" + *key.ApiKey.ServiceAccountId
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key.Key).ExpectStatus(http.StatusOK).Send(t)

	list := listServiceAccounts(t, server, admin)
	require.Len(t, list, 2)
	assert.Equal(t, "ci-bot", list[0].Name)
	assert.Equal(t, "deploy", list[1].Name)
	assert.Equal(t, 1, list[1].KeyCount)
	assert.NotNil(t, list[1].LastUsedAt)

	var details api.ServiceAccountDetailsResponse
	server.Client().Get(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.Len(t, details.ApiKeys, 1)
	assert.Equal(t, key.ApiKey.Id, details.ApiKeys[0].Id)

	newName, viewer := "deploy-bot", api.UserRoleViewer
	var updated api.ServiceAccountResponse
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Name: &newName, Role: &viewer}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	assert.Equal(t, "deploy-bot", updated.ServiceAccount.Name)
	assert.Equal(t, api.UserRoleViewer, updated.ServiceAccount.Role)
	assert.Equal(t, 1, updated.ServiceAccount.KeyCount)
	var keyAfter api.APIKeyResponse
	server.Client().Get("/api/v1/api-keys/"+key.ApiKey.Id).WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &keyAfter)
	assert.Equal(t, api.UserRoleViewer, keyAfter.ApiKey.Role)
	assert.Equal(t, "deploy-bot", *keyAfter.ApiKey.ServiceAccountName)

	taken := "CI-bot"
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Name: &taken}).
		WithBearerToken(admin).ExpectStatus(http.StatusConflict).Send(t)

	disabled, enabled := true, false
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Disabled: &disabled}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key.Key).ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Disabled: &enabled}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key.Key).ExpectStatus(http.StatusOK).Send(t)

	server.Client().Delete(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key.Key).ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Get(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	assert.Equal(t, []string{"ci-bot"}, serviceAccountNames(listServiceAccounts(t, server, admin)))
	assert.Empty(t, listAPIKeyNames(t, server, admin))
}

// A namespace manager manages only accounts whose only roles are grants on
// namespaces it manages. Any other account is not listed and answers 404, and
// a change that would leave an account the manager cannot manage answers
// 403.
func TestServiceAccounts_NamespaceManager(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	admin := getAdminToken(t, server)
	manager := createNamespaceManagerKey(t, server, admin)

	serverWide := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "server-wide", Role: api.UserRoleOperator})
	serverWidePath := serviceAccountsPath + "/" + serverWide.Id
	name := "renamed"
	server.Client().Get(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Patch(serverWidePath, api.UpdateServiceAccountRequest{Name: &name}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)

	noWorkspace := &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}}
	namespaceAccount := func(name string, grants ...api.NamespaceGrant) api.CreateServiceAccountRequest {
		return api.CreateServiceAccountRequest{
			Name: name, Role: api.UserRoleViewer, WorkspaceAccess: noWorkspace, NamespaceGrants: &grants,
		}
	}
	runner := createServiceAccount(t, server, manager.Key,
		namespaceAccount("payments-runner", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleOperator}))
	assert.Equal(t, []string{"payments-runner"}, serviceAccountNames(listServiceAccounts(t, server, manager.Key)))

	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "wide", Role: api.UserRoleViewer}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post(serviceAccountsPath,
		namespaceAccount("infra-runner", api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleOperator})).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)

	runnerPath := serviceAccountsPath + "/" + runner.Id
	withInfra := api.NamespaceGrants{
		{Namespace: "payments", Role: api.UserRoleOperator},
		{Namespace: "infra", Role: api.UserRoleViewer},
	}
	server.Client().Patch(runnerPath, api.UpdateServiceAccountRequest{NamespaceGrants: &withInfra}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)
	raised := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleManager}}
	var updated api.ServiceAccountResponse
	server.Client().Patch(runnerPath, api.UpdateServiceAccountRequest{NamespaceGrants: &raised}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	assert.Equal(t, raised, *updated.ServiceAccount.NamespaceGrants)

	server.Client().Delete(runnerPath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNoContent).Send(t)

	developer := createAPIKey(t, server, admin,
		newNamespaceAPIKeyRequest("payments-developer", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleDeveloper}))
	server.Client().Get(serviceAccountsPath).WithBearerToken(developer.Key).ExpectStatus(http.StatusForbidden).Send(t)
}

// A caller who may not manage an account gets 404 for it even when the keys
// cannot be read, since the account alone decides; reading an account the
// caller manages does fail.
func TestServiceAccounts_HiddenWithoutKeyRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder of mode 0000")
	}
	if runtime.GOOS == "windows" {
		t.Skip("a folder mode of 0 does not stop a read on Windows")
	}
	server := setupNamespacesAuthServer(t, "payments")
	admin := getAdminToken(t, server)
	createUser(t, server, admin, newNamespaceUserRequest("pm", api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleManager}))
	var login api.LoginResponse
	server.Client().Post("/api/v1/auth/login", api.LoginRequest{Username: "pm", Password: "testpass123"}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &login)
	hidden := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "server-wide", Role: api.UserRoleOperator})
	managed := createServiceAccount(t, server, login.Token, api.CreateServiceAccountRequest{
		Name: "payments-runner", Role: api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		NamespaceGrants: &api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleOperator}},
	})
	createAccountKey(t, server, admin, "ci-1", "ci")

	keysDir := server.Config.Paths.APIKeysDir
	require.NoError(t, os.Chmod(keysDir, 0))
	t.Cleanup(func() { _ = os.Chmod(keysDir, 0o750) })

	hiddenPath := serviceAccountsPath + "/" + hidden.Id
	description := "x"
	server.Client().Get(hiddenPath).WithBearerToken(login.Token).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Patch(hiddenPath, api.UpdateServiceAccountRequest{Description: &description}).
		WithBearerToken(login.Token).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(hiddenPath).WithBearerToken(login.Token).ExpectStatus(http.StatusNotFound).Send(t)
	managedPath := serviceAccountsPath + "/" + managed.Id
	server.Client().Get(managedPath).WithBearerToken(login.Token).
		ExpectStatus(http.StatusInternalServerError).Send(t)
}

func serviceAccountNames(accounts []api.ServiceAccount) []string {
	names := make([]string, 0, len(accounts))
	for _, account := range accounts {
		names = append(names, account.Name)
	}
	return names
}

// Each account change writes its audit entry, a PATCH that also changes
// disabled writes two, and creating a service-account key through
// /api-keys writes the account's. No entry or answer holds a key secret.
func TestServiceAccounts_Audit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true })
	admin := getAdminToken(t, server)

	key := createAccountKey(t, server, admin, "deploy-1", "deploy")
	accountPath := serviceAccountsPath + "/" + *key.ApiKey.ServiceAccountId
	// Resending the account's current role through /api-keys changes the
	// key's record only.
	operator := api.UserRoleOperator
	server.Client().Patch("/api/v1/api-keys/"+key.ApiKey.Id, api.UpdateAPIKeyRequest{Role: &operator}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	name, disabled, enabled := "deploy-bot", true, false
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Name: &name, Disabled: &disabled}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Disabled: &enabled}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	answers := []string{
		server.Client().Get(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Body,
		server.Client().Get(serviceAccountsPath).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Body,
	}
	server.Client().Delete(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)

	resp := server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	var logs api.AuditLogsResponse
	resp.Unmarshal(t, &logs)
	var actions []string
	for _, entry := range logs.Entries {
		actions = append(actions, entry.Action)
	}
	assert.ElementsMatch(t, []string{
		"service_account_create", "api_key_create", "api_key_update",
		"service_account_update", "service_account_disable",
		"service_account_enable",
		"service_account_delete",
	}, actions)
	for _, body := range append(answers, resp.Body) {
		assert.NotContains(t, body, key.Key)
	}
}

// Deleting a namespace deletes an account whose only role was its grant
// there, and writes the account's service_account_delete entry as the user
// who deleted the namespace, with no entry for the account's keys.
func TestServiceAccounts_NamespaceDeleteAudit(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true }, "payments")
	admin := getAdminToken(t, server)
	account := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{
		Name:            "payments-bot",
		Role:            api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		NamespaceGrants: &api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleOperator}},
	})
	key := createServiceAccountKey(t, server, admin, account.Id, "payments-bot-1")

	server.Client().Delete("/api/v1/namespaces/payments").WithBearerToken(admin).
		ExpectStatus(http.StatusNoContent).Send(t)

	resp := server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	var logs api.AuditLogsResponse
	resp.Unmarshal(t, &logs)
	var deletes []api.AuditEntry
	for _, entry := range logs.Entries {
		assert.NotEqual(t, "api_key_delete", entry.Action)
		if entry.Action == "service_account_delete" {
			deletes = append(deletes, entry)
		}
	}
	require.Len(t, deletes, 1)
	assert.Equal(t, "admin", deletes[0].Username)
	require.NotNil(t, deletes[0].Details)
	assert.Contains(t, *deletes[0].Details, account.Id)
	assert.Contains(t, *deletes[0].Details, "payments-bot")
	assert.NotContains(t, resp.Body, key.Key)
}

// createServiceAccountKey creates a key named name on the account with the
// given ID through /service-accounts.
func createServiceAccountKey(t *testing.T, server test.Server, token, accountID, name string) api.CreateAPIKeyResponse {
	t.Helper()
	var created api.CreateAPIKeyResponse
	server.Client().Post(serviceAccountsPath+"/"+accountID+"/keys", newServiceAccountKeyRequest(name)).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &created)
	require.NotEmpty(t, created.Key)
	return created
}

func newServiceAccountKeyRequest(name string) api.CreateServiceAccountKeyRequest {
	return api.CreateServiceAccountKeyRequest{
		Name:            name,
		AllowedSurfaces: []api.CreateServiceAccountKeyRequestAllowedSurfaces{api.CreateServiceAccountKeyRequestAllowedSurfacesRestApi},
	}
}

// An account from the configuration is marked as such, with its key, and
// answers 403 to every change but disable and enable.
func TestServiceAccounts_Managed(t *testing.T) {
	t.Parallel()
	key := "dagu_" + strings.Repeat("a1", 20)
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		cfg.Server.Auth.Builtin.ServiceAccounts = []config.ServiceAccount{{
			Name: "orqlet", Role: auth.RoleOperator, AllowedSurfaces: []auth.APIKeySurface{auth.APIKeySurfaceREST}, APIKey: key,
		}}
	})
	admin := getAdminToken(t, server)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key).ExpectStatus(http.StatusOK).Send(t)

	list := listServiceAccounts(t, server, admin)
	require.Len(t, list, 1)
	account := list[0]
	require.NotNil(t, account.ManagedBy)
	assert.Equal(t, api.ServiceAccountManagerConfig, *account.ManagedBy)
	var details api.ServiceAccountDetailsResponse
	accountPath := serviceAccountsPath + "/" + account.Id
	server.Client().Get(accountPath).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.Len(t, details.ApiKeys, 1)
	keyID := details.ApiKeys[0].Id
	require.NotNil(t, details.ApiKeys[0].ServiceAccountManagedBy)

	name, disabled := "renamed", true
	for _, request := range []*test.Request{
		server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Name: &name}),
		server.Client().Delete(accountPath),
		server.Client().Post(accountPath+"/keys", newServiceAccountKeyRequest("extra")),
		server.Client().Patch(accountPath+"/keys/"+keyID, api.UpdateServiceAccountKeyRequest{Name: &name}),
		server.Client().Delete(accountPath + "/keys/" + keyID),
		server.Client().Patch("/api/v1/api-keys/"+keyID, api.UpdateAPIKeyRequest{Name: &name}),
		server.Client().Delete("/api/v1/api-keys/" + keyID),
	} {
		request.WithBearerToken(admin).ExpectStatus(http.StatusForbidden).Send(t)
	}
	server.Client().Patch(accountPath, api.UpdateServiceAccountRequest{Disabled: &disabled}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(key).ExpectStatus(http.StatusUnauthorized).Send(t)
}

// An account's keys run as the account and are listed with it and through
// /api-keys. Each key changes and goes on its own. Under an account, a key
// of another account is not found, and the 11th key answers 409.
func TestServiceAccounts_Keys(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	admin := getAdminToken(t, server)
	account := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "ci-bot", Role: api.UserRoleOperator})
	keysPath := serviceAccountsPath + "/" + account.Id + "/keys"

	first := createServiceAccountKey(t, server, admin, account.Id, "ci-1")
	second := createServiceAccountKey(t, server, admin, account.Id, "ci-2")
	assert.Equal(t, account.Id, *first.ApiKey.ServiceAccountId)
	assert.Equal(t, "ci-bot", *first.ApiKey.ServiceAccountName)
	assert.Equal(t, api.UserRoleOperator, first.ApiKey.Role)
	for _, secret := range []string{first.Key, second.Key} {
		server.Client().Get("/api/v1/dag-runs").WithBearerToken(secret).ExpectStatus(http.StatusOK).Send(t)
	}
	assert.Equal(t, 2, listServiceAccounts(t, server, admin)[0].KeyCount)
	var details api.ServiceAccountDetailsResponse
	server.Client().Get(serviceAccountsPath+"/"+account.Id).WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	require.Len(t, details.ApiKeys, 2)
	assert.Equal(t, []string{"ci-1", "ci-2"}, []string{details.ApiKeys[0].Name, details.ApiKeys[1].Name})
	var keys api.APIKeysListResponse
	server.Client().Get("/api/v1/api-keys").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &keys)
	require.Len(t, keys.ApiKeys, 2)
	for _, key := range keys.ApiKeys {
		assert.Equal(t, account.Id, *key.ServiceAccountId)
	}

	name := "ci-first"
	mcpOnly := []api.UpdateServiceAccountKeyRequestAllowedSurfaces{api.UpdateServiceAccountKeyRequestAllowedSurfacesMcp}
	var updated api.APIKeyResponse
	server.Client().Patch(keysPath+"/"+first.ApiKey.Id, api.UpdateServiceAccountKeyRequest{Name: &name, AllowedSurfaces: &mcpOnly}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	assert.Equal(t, "ci-first", updated.ApiKey.Name)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(first.Key).ExpectStatus(http.StatusForbidden).Send(t)

	other := createAccountKey(t, server, admin, "other-1", "other")
	server.Client().Patch(keysPath+"/"+other.ApiKey.Id, api.UpdateServiceAccountKeyRequest{Name: &name}).
		WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(keysPath + "/" + other.ApiKey.Id).WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(serviceAccountsPath + "/missing/keys/" + first.ApiKey.Id).
		WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Post(serviceAccountsPath+"/missing/keys", newServiceAccountKeyRequest("orphan")).
		WithBearerToken(admin).ExpectStatus(http.StatusNotFound).Send(t)

	server.Client().Delete(keysPath + "/" + first.ApiKey.Id).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(first.Key).ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(second.Key).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get(serviceAccountsPath+"/"+account.Id).WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	assert.Equal(t, 1, details.ServiceAccount.KeyCount)

	for i := 2; i <= 10; i++ {
		createServiceAccountKey(t, server, admin, account.Id, fmt.Sprintf("ci-%d", i+1))
	}
	resp := server.Client().Post(keysPath, newServiceAccountKeyRequest("ci-12")).
		WithBearerToken(admin).ExpectStatus(http.StatusConflict).Send(t)
	assert.Contains(t, resp.Body, "at most 10 keys")
}

// An account's key takes expiresAt on create and change. Once expired it
// fails and stays listed with its account, marked expired, while the
// account's other key works. A create with a past time answers 400.
func TestServiceAccounts_KeyExpiry(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	admin := getAdminToken(t, server)
	account := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "ci-bot", Role: api.UserRoleOperator})
	keysPath := serviceAccountsPath + "/" + account.Id + "/keys"
	past := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)

	request := newServiceAccountKeyRequest("ci-1")
	request.ExpiresAt = &past
	server.Client().Post(keysPath, request).WithBearerToken(admin).ExpectStatus(http.StatusBadRequest).Send(t)
	first := createServiceAccountKey(t, server, admin, account.Id, "ci-1")
	second := createServiceAccountKey(t, server, admin, account.Id, "ci-2")

	var updated api.APIKeyResponse
	server.Client().Patch(keysPath+"/"+first.ApiKey.Id, api.UpdateServiceAccountKeyRequest{ExpiresAt: api.NullableTime{Set: true, Time: &past}}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	require.NotNil(t, updated.ApiKey.ExpiresAt)
	assert.True(t, past.Equal(*updated.ApiKey.ExpiresAt))
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(first.Key).ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(second.Key).ExpectStatus(http.StatusOK).Send(t)

	var details api.ServiceAccountDetailsResponse
	server.Client().Get(serviceAccountsPath+"/"+account.Id).WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	assert.Equal(t, 2, details.ServiceAccount.KeyCount)
	require.Len(t, details.ApiKeys, 2)
	assert.Equal(t, []bool{true, false}, []bool{valueOf(details.ApiKeys[0].Expired), valueOf(details.ApiKeys[1].Expired)})
}

// A namespace manager manages the keys of an account it manages, and gets 404
// for the keys of any other account.
func TestServiceAccounts_KeysNamespaceManager(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServer(t, "payments", "infra")
	admin := getAdminToken(t, server)
	manager := createNamespaceManagerKey(t, server, admin)
	runner := createServiceAccount(t, server, manager.Key, api.CreateServiceAccountRequest{
		Name: "payments-runner", Role: api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		NamespaceGrants: &api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleOperator}},
	})
	serverWide := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "server-wide", Role: api.UserRoleOperator})
	wideKey := createServiceAccountKey(t, server, admin, serverWide.Id, "wide-1")

	key := createServiceAccountKey(t, server, manager.Key, runner.Id, "runner-1")
	name := "runner-first"
	server.Client().Patch(serviceAccountsPath+"/"+runner.Id+"/keys/"+key.ApiKey.Id, api.UpdateServiceAccountKeyRequest{Name: &name}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusOK).Send(t)

	widePath := serviceAccountsPath + "/" + serverWide.Id + "/keys"
	server.Client().Post(widePath, newServiceAccountKeyRequest("wide-2")).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Patch(widePath+"/"+wideKey.ApiKey.Id, api.UpdateServiceAccountKeyRequest{Name: &name}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(widePath + "/" + wideKey.ApiKey.Id).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(serviceAccountsPath + "/" + runner.Id + "/keys/" + key.ApiKey.Id).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNoContent).Send(t)
}

// Through /api-keys, a change to the access or account name of a key whose
// account holds other keys answers 409 naming the account and changes
// nothing. Deleting one of its keys leaves the account, after which such a
// change applies to the account.
func TestServiceAccounts_APIKeysOnSharedAccount(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	admin := getAdminToken(t, server)
	account := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "ci-bot", Role: api.UserRoleOperator})
	first := createServiceAccountKey(t, server, admin, account.Id, "ci-1")
	second := createServiceAccountKey(t, server, admin, account.Id, "ci-2")
	keyPath := "/api/v1/api-keys/" + first.ApiKey.Id

	viewer, operator, renamed, current := api.UserRoleViewer, api.UserRoleOperator, "renamed", "ci-bot"
	for _, change := range []api.UpdateAPIKeyRequest{
		{Role: &viewer},
		{ServiceAccountName: &renamed},
	} {
		resp := server.Client().Patch(keyPath, change).WithBearerToken(admin).ExpectStatus(http.StatusConflict).Send(t)
		assert.Contains(t, resp.Body, `\"ci-bot\"`)
		assert.Contains(t, resp.Body, account.Id)
	}
	keyName := "ci-first"
	server.Client().Patch(keyPath, api.UpdateAPIKeyRequest{Role: &operator, ServiceAccountName: &current, Name: &keyName}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	list := listServiceAccounts(t, server, admin)
	require.Len(t, list, 1)
	assert.Equal(t, "ci-bot", list[0].Name)
	assert.Equal(t, api.UserRoleOperator, list[0].Role)

	server.Client().Delete("/api/v1/api-keys/" + second.ApiKey.Id).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Get("/api/v1/dag-runs").WithBearerToken(first.Key).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Patch(keyPath, api.UpdateAPIKeyRequest{Role: &viewer}).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	list = listServiceAccounts(t, server, admin)
	require.Len(t, list, 1)
	assert.Equal(t, api.UserRoleViewer, list[0].Role)
	assert.Equal(t, 1, list[0].KeyCount)
}

// Each key create, change, and delete, through /service-accounts and through
// /api-keys, writes an api_key entry that names the key's account. No entry
// and no answer other than the create holds a key secret.
func TestServiceAccounts_KeyAudit(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true })
	admin := getAdminToken(t, server)
	account := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "ci-bot", Role: api.UserRoleOperator})
	keysPath := serviceAccountsPath + "/" + account.Id + "/keys"

	created := createServiceAccountKey(t, server, admin, account.Id, "ci-1")
	listed := createServiceAccountKey(t, server, admin, account.Id, "ci-2")
	name := "ci-first"
	answers := []string{
		server.Client().Patch(keysPath+"/"+created.ApiKey.Id, api.UpdateServiceAccountKeyRequest{Name: &name}).
			WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Body,
		server.Client().Get("/api/v1/api-keys").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Body,
		server.Client().Get(serviceAccountsPath + "/" + account.Id).WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Body,
	}
	description := "deploys"
	server.Client().Patch("/api/v1/api-keys/"+listed.ApiKey.Id, api.UpdateAPIKeyRequest{Description: &description}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Delete(keysPath + "/" + created.ApiKey.Id).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)
	server.Client().Delete("/api/v1/api-keys/" + listed.ApiKey.Id).WithBearerToken(admin).ExpectStatus(http.StatusNoContent).Send(t)

	resp := server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	var logs api.AuditLogsResponse
	resp.Unmarshal(t, &logs)
	var actions []string
	for _, entry := range logs.Entries {
		if !strings.HasPrefix(entry.Action, "api_key_") {
			continue
		}
		actions = append(actions, entry.Action)
		require.NotNil(t, entry.Details, entry.Action)
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		assert.Equal(t, account.Id, details["service_account_id"], entry.Action)
		assert.Equal(t, "ci-bot", details["service_account_name"], entry.Action)
	}
	assert.ElementsMatch(t, []string{
		"api_key_create", "api_key_create", "api_key_update", "api_key_update", "api_key_delete", "api_key_delete",
	}, actions)
	for _, body := range append(answers, resp.Body) {
		assert.NotContains(t, body, created.Key)
		assert.NotContains(t, body, listed.Key)
	}
}

// A rename through /api-keys to a taken name stores a numbered name, and
// the key's audit entry names the account as stored.
func TestServiceAccounts_KeyAuditNamesStoredAccount(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true })
	admin := getAdminToken(t, server)
	createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "taken", Role: api.UserRoleViewer})
	key := createAccountKey(t, server, admin, "solo-1", "solo")

	taken := "taken"
	var updated api.APIKeyResponse
	server.Client().Patch("/api/v1/api-keys/"+key.ApiKey.Id, api.UpdateAPIKeyRequest{ServiceAccountName: &taken}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	require.Equal(t, "taken-2", *updated.ApiKey.ServiceAccountName)

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	found := false
	for _, entry := range logs.Entries {
		if entry.Action != "api_key_update" {
			continue
		}
		found = true
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		assert.Equal(t, "taken-2", details["service_account_name"])
	}
	assert.True(t, found)
}

// A caller that is itself a service-account key creates a key on another
// account. The entry names the account of the new key, and the caller as
// its subject.
func TestServiceAccounts_KeyAuditByServiceAccountCaller(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.Audit.Enabled = true })
	admin := getAdminToken(t, server)
	caller := createAccountKey(t, server, admin, "ops-1", "ops")
	callerToken := caller.Key
	adminRole := api.UserRoleAdmin
	server.Client().Patch("/api/v1/api-keys/"+caller.ApiKey.Id, api.UpdateAPIKeyRequest{Role: &adminRole}).
		WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t)
	target := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "ci-bot", Role: api.UserRoleViewer})
	createServiceAccountKey(t, server, callerToken, target.Id, "ci-1")

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=api_key").WithBearerToken(admin).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	found := false
	for _, entry := range logs.Entries {
		if entry.Action != "api_key_create" || entry.Details == nil || !strings.Contains(*entry.Details, "ci-1") {
			continue
		}
		found = true
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(*entry.Details), &details))
		assert.Equal(t, target.Id, details["service_account_id"])
		assert.Equal(t, "ci-bot", details["service_account_name"])
		assert.Equal(t, *caller.ApiKey.ServiceAccountId, details["subject_id"])
	}
	assert.True(t, found)
}
