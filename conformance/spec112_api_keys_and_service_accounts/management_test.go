// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec112_api_keys_and_service_accounts_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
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

// TestServiceAccountKeys proves Spec 112 "Management API" for keys. Two keys
// of one account run as the account, deleting one leaves the other working,
// and the 11th key of an account answers 409. The account's 10 keys are
// stored before the start, since a server without a license creates no more
// than 2 keys in all.
func TestServiceAccountKeys(t *testing.T) {
	t.Parallel()
	const accountID = "0d6c3f5e-8a41-4b7e-9c2d-5e1f7a3b9c60"
	keyIDs := make([]string, 10)
	secrets := make([]string, 10)
	in := startWith(t, func(home string) {
		for i := range keyIDs {
			keyIDs[i] = fmt.Sprintf("7a0c1e2d-5b3f-4a6e-8d9c-%012d", i)
			secrets[i] = fmt.Sprintf("dagu_conformanceFleetKey%02d", i)
			writeKey(t, home, keyIDs[i], fmt.Sprintf("fleet-%d", i+1), accountID, "fleet", secrets[i])
		}
	})
	accountPath := "/api/v1/service-accounts/" + accountID

	code, body := in.do(t, http.MethodGet, accountPath, in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
	var details struct {
		ServiceAccount struct {
			KeyCount int `json:"keyCount"`
		} `json:"serviceAccount"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &details))
	assert.Equal(t, 10, details.ServiceAccount.KeyCount)
	code, body = in.do(t, http.MethodPost, accountPath+"/keys", in.admin, `{"name":"fleet-11","allowedSurfaces":["rest_api"]}`)
	assert.Equal(t, http.StatusConflict, code, body)

	assert.Equal(t, "fleet", in.startedBy(t, secrets[0]))
	assert.Equal(t, "fleet", in.startedBy(t, secrets[1]))

	code, body = in.do(t, http.MethodDelete, accountPath+"/keys/"+keyIDs[0], in.admin, "")
	require.Equal(t, http.StatusNoContent, code, body)
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs", secrets[0], "")
	assert.Equal(t, http.StatusUnauthorized, code, body)
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs", secrets[1], "")
	assert.Equal(t, http.StatusOK, code, body)
}

// startedBy starts the hello DAG with token, waits for the run to succeed,
// and returns the trigger actor the run records.
func (in *instance) startedBy(t *testing.T, token string) string {
	t.Helper()
	code, body := in.do(t, http.MethodPost, "/api/v1/dags/hello/start", token, "{}")
	require.Equal(t, http.StatusOK, code, body)
	var started struct {
		DagRunID string `json:"dagRunId"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &started))
	var actor string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		code, body := in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+started.DagRunID, token, "")
		if !assert.Equal(c, http.StatusOK, code, body) {
			return
		}
		var run struct {
			Details struct {
				TriggerActor string `json:"triggerActor"`
				StatusLabel  string `json:"statusLabel"`
			} `json:"dagRunDetails"`
		}
		assert.NoError(c, json.Unmarshal([]byte(body), &run))
		actor = run.Details.TriggerActor
		assert.Equal(c, "succeeded", run.Details.StatusLabel)
	}, harness.WaitTimeout(t), 200*time.Millisecond)
	return actor
}

// TestKeyExpiry proves Spec 112 "Keys" and "Authentication" for expiresAt.
// A key created with an expiry works. Once a change moves the expiry two
// seconds ahead and that time passes, the key answers as an unknown key
// does, status and body, and stays listed with its account, marked expired.
// The account's other key keeps working. The create's expiry is an hour
// ahead, so a slow host cannot expire the key before its first request.
func TestKeyExpiry(t *testing.T) {
	t.Parallel()
	in := start(t)
	accountPath := "/api/v1/service-accounts/api_key:" + keyID
	expiry := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339Nano) }

	code, body := in.do(t, http.MethodPost, accountPath+"/keys", in.admin,
		`{"name":"short-lived","allowedSurfaces":["rest_api"],"expiresAt":"`+expiry(time.Hour)+`"}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		Key    string `json:"key"`
		APIKey struct {
			ID string `json:"id"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs", created.Key, "")
	require.Equal(t, http.StatusOK, code, body)
	code, body = in.do(t, http.MethodPatch, accountPath+"/keys/"+created.APIKey.ID, in.admin,
		`{"expiresAt":"`+expiry(2*time.Second)+`"}`)
	require.Equal(t, http.StatusOK, code, body)

	_, unknown := in.do(t, http.MethodGet, "/api/v1/dag-runs", "dagu_conformanceUnknownKey", "")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		code, body := in.do(t, http.MethodGet, "/api/v1/dag-runs", created.Key, "")
		assert.Equal(c, http.StatusUnauthorized, code, body)
		assert.Equal(c, unknown, body)
	}, harness.WaitTimeout(t), 200*time.Millisecond)
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs", keySecret, "")
	assert.Equal(t, http.StatusOK, code, body)

	code, body = in.do(t, http.MethodGet, accountPath, in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
	var details struct {
		APIKeys []struct {
			Name    string `json:"name"`
			Expired bool   `json:"expired"`
		} `json:"apiKeys"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &details))
	expired := map[string]bool{}
	for _, key := range details.APIKeys {
		expired[key.Name] = key.Expired
	}
	assert.Equal(t, map[string]bool{"deploy": false, "short-lived": true}, expired)
}
