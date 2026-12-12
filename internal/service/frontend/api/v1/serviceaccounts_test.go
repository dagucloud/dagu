// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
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

// A project manager manages only accounts whose only roles are grants on
// projects it manages. Any other account is not listed and answers 404, and
// a change that would leave an account the manager cannot manage answers
// 403.
func TestServiceAccounts_ProjectManager(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServer(t, "payments", "infra")
	admin := getAdminToken(t, server)
	manager := createProjectManagerKey(t, server, admin)

	serverWide := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "server-wide", Role: api.UserRoleOperator})
	serverWidePath := serviceAccountsPath + "/" + serverWide.Id
	name := "renamed"
	server.Client().Get(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Patch(serverWidePath, api.UpdateServiceAccountRequest{Name: &name}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)
	server.Client().Delete(serverWidePath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNotFound).Send(t)

	noWorkspace := &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}}
	projectAccount := func(name string, grants ...api.ProjectGrant) api.CreateServiceAccountRequest {
		return api.CreateServiceAccountRequest{
			Name: name, Role: api.UserRoleViewer, WorkspaceAccess: noWorkspace, ProjectGrants: &grants,
		}
	}
	runner := createServiceAccount(t, server, manager.Key,
		projectAccount("payments-runner", api.ProjectGrant{Project: "payments", Role: api.UserRoleOperator}))
	assert.Equal(t, []string{"payments-runner"}, serviceAccountNames(listServiceAccounts(t, server, manager.Key)))

	server.Client().Post(serviceAccountsPath, api.CreateServiceAccountRequest{Name: "wide", Role: api.UserRoleViewer}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post(serviceAccountsPath,
		projectAccount("infra-runner", api.ProjectGrant{Project: "infra", Role: api.UserRoleOperator})).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)

	runnerPath := serviceAccountsPath + "/" + runner.Id
	withInfra := api.ProjectGrants{
		{Project: "payments", Role: api.UserRoleOperator},
		{Project: "infra", Role: api.UserRoleViewer},
	}
	server.Client().Patch(runnerPath, api.UpdateServiceAccountRequest{ProjectGrants: &withInfra}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusForbidden).Send(t)
	raised := api.ProjectGrants{{Project: "payments", Role: api.UserRoleManager}}
	var updated api.ServiceAccountResponse
	server.Client().Patch(runnerPath, api.UpdateServiceAccountRequest{ProjectGrants: &raised}).
		WithBearerToken(manager.Key).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &updated)
	assert.Equal(t, raised, *updated.ServiceAccount.ProjectGrants)

	server.Client().Delete(runnerPath).WithBearerToken(manager.Key).ExpectStatus(http.StatusNoContent).Send(t)

	developer := createAPIKey(t, server, admin,
		newProjectAPIKeyRequest("payments-developer", api.ProjectGrant{Project: "payments", Role: api.UserRoleDeveloper}))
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
	server := setupProjectsAuthServer(t, "payments")
	admin := getAdminToken(t, server)
	createUser(t, server, admin, newProjectUserRequest("pm", api.ProjectGrant{Project: "payments", Role: api.UserRoleManager}))
	var login api.LoginResponse
	server.Client().Post("/api/v1/auth/login", api.LoginRequest{Username: "pm", Password: "testpass123"}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &login)
	hidden := createServiceAccount(t, server, admin, api.CreateServiceAccountRequest{Name: "server-wide", Role: api.UserRoleOperator})
	managed := createServiceAccount(t, server, login.Token, api.CreateServiceAccountRequest{
		Name: "payments-runner", Role: api.UserRoleViewer,
		WorkspaceAccess: &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{}},
		ProjectGrants:   &api.ProjectGrants{{Project: "payments", Role: api.UserRoleOperator}},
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
