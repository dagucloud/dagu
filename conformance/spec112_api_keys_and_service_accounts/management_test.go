// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec112_api_keys_and_service_accounts_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type serviceAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// createKey creates a service-account key through /api-keys and returns its
// secret and the ID of its account.
func (in *instance) createKey(t *testing.T, body string) (secret, accountID string) {
	t.Helper()
	code, answer := in.do(t, http.MethodPost, "/api/v1/api-keys", in.admin, body)
	require.Equal(t, http.StatusCreated, code, answer)
	var created struct {
		Key    string `json:"key"`
		APIKey struct {
			ServiceAccountID string `json:"serviceAccountId"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &created))
	return created.Key, created.APIKey.ServiceAccountID
}

// TestManageServiceAccounts proves Spec 112 "Management API" for accounts.
// An admin creates and changes an account, and a taken name answers 409.
// Disabling an account fails its key with 401, enabling restores it, and
// deleting the account deletes the key. A project manager gets 404 for an
// account with a server-wide role.
func TestManageServiceAccounts(t *testing.T) {
	t.Parallel()
	in := start(t, "DAGU_EXPERIMENTAL_PROJECTS=true")
	code, body := in.do(t, http.MethodPost, "/api/v1/projects", in.admin, `{"name":"payments"}`)
	require.Equal(t, http.StatusCreated, code, body)

	code, body = in.do(t, http.MethodPost, "/api/v1/service-accounts", in.admin, `{"name":"deploy-bot","role":"operator"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		ServiceAccount serviceAccount `json:"serviceAccount"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	assert.Equal(t, "operator", created.ServiceAccount.Role)
	deployPath := "/api/v1/service-accounts/" + created.ServiceAccount.ID

	code, body = in.do(t, http.MethodPost, "/api/v1/service-accounts", in.admin, `{"name":"DEPLOY-BOT","role":"viewer"}`)
	assert.Equal(t, http.StatusConflict, code, body)

	code, body = in.do(t, http.MethodPatch, deployPath, in.admin, `{"name":"release-bot","role":"viewer"}`)
	require.Equal(t, http.StatusOK, code, body)
	var changed struct {
		ServiceAccount serviceAccount `json:"serviceAccount"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &changed))
	assert.Equal(t, "release-bot", changed.ServiceAccount.Name)
	assert.Equal(t, "viewer", changed.ServiceAccount.Role)

	secret, accountID := in.createKey(t, `{"name":"ci-1","role":"operator","allowedSurfaces":["rest_api"],`+
		`"attributionClass":"service_account","serviceAccountName":"ci"}`)
	ciPath := "/api/v1/service-accounts/" + accountID
	requireStatus := func(want int, method, path, token, body string) {
		t.Helper()
		code, answer := in.do(t, method, path, token, body)
		require.Equal(t, want, code, "%s %s: %s", method, path, answer)
	}
	requireStatus(http.StatusOK, http.MethodGet, "/api/v1/dag-runs", secret, "")
	requireStatus(http.StatusOK, http.MethodPatch, ciPath, in.admin, `{"disabled":true}`)
	requireStatus(http.StatusUnauthorized, http.MethodGet, "/api/v1/dag-runs", secret, "")
	requireStatus(http.StatusOK, http.MethodPatch, ciPath, in.admin, `{"disabled":false}`)
	requireStatus(http.StatusOK, http.MethodGet, "/api/v1/dag-runs", secret, "")
	requireStatus(http.StatusNoContent, http.MethodDelete, ciPath, in.admin, "")
	requireStatus(http.StatusUnauthorized, http.MethodGet, "/api/v1/dag-runs", secret, "")
	requireStatus(http.StatusNotFound, http.MethodGet, ciPath, in.admin, "")

	// The key limit of a server without a license counts the deleted key no
	// more, so the manager's key fits.
	manager, _ := in.createKey(t, `{"name":"payments-manager","role":"viewer",`+
		`"workspaceAccess":{"all":false,"grants":[]},"projectGrants":[{"project":"payments","role":"manager"}],`+
		`"allowedSurfaces":["rest_api"],"attributionClass":"service_account"}`)
	requireStatus(http.StatusNotFound, http.MethodGet, deployPath, manager, "")
	requireStatus(http.StatusNotFound, http.MethodPatch, deployPath, manager, `{"disabled":true}`)
	requireStatus(http.StatusNotFound, http.MethodDelete, deployPath, manager, "")
	code, body = in.do(t, http.MethodGet, "/api/v1/service-accounts", manager, "")
	require.Equal(t, http.StatusOK, code, body)
	assert.NotContains(t, body, created.ServiceAccount.ID)
}
