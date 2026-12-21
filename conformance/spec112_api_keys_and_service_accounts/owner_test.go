// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec112_api_keys_and_service_accounts_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const aliceID = "0b9d6c1e-3f2a-4c5b-8e7d-1a2b3c4d5e6f"

// writeAlice stores user alice, whose only role is a grant of role on the
// namespace with the given ID. The users API needs a license, so the test
// writes the record as the server stores it; the server reads it on use.
func writeAlice(t *testing.T, home, namespaceID, role string) {
	t.Helper()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record, err := json.Marshal(map[string]any{
		"id":               aliceID,
		"username":         "alice",
		"password_hash":    "",
		"role":             "viewer",
		"workspace_access": map[string]any{"all": false, "grants": []any{}},
		"namespace_grants": []map[string]string{{"namespace_id": namespaceID, "role": role}},
		"created_at":       created,
		"updated_at":       created,
	})
	require.NoError(t, err)
	path := filepath.Join(home, "data", "users", aliceID+".json")
	require.NoError(t, os.WriteFile(path+".tmp", record, 0o600))
	require.NoError(t, os.Rename(path+".tmp", path))
}

// namespaceID returns the ID that the registry gives the named namespace.
func namespaceID(t *testing.T, home, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "data", "namespaces.json"))
	require.NoError(t, err)
	var registry struct {
		Namespaces []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"namespaces"`
	}
	require.NoError(t, json.Unmarshal(data, &registry))
	for _, p := range registry.Namespaces {
		if p.Name == name {
			return p.ID
		}
	}
	require.FailNow(t, "the namespace is not registered", name)
	return ""
}

// TestUserKeyFollowsOwner proves Spec 112 "A User's Key Follows Its Owner":
// a key that is developer in a namespace whose owner is viewer there can read
// and cannot run, answers viewer there as its effective access while its own
// grant stays developer, and can run once the owner becomes developer.
func TestUserKeyFollowsOwner(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "dagu")
	environment := append(serverEnv(home), "DAGU_EXPERIMENTAL_NAMESPACES=true")
	dagu := harness.NewRunner(t)
	dagu.RunWithEnv(environment, "namespace", "create", "intraday").ExpectExitCode(0)
	dag := filepath.Join(home, "namespaces", "intraday", "forecast.yaml")
	require.NoError(t, os.WriteFile(dag, []byte("steps:\n  - run: echo forecast\n"), 0o600))
	in := serve(t, dagu, environment, "server")
	// The server opens the namespace's stores once it has read the registry.
	require.Eventually(t, func() bool {
		code, _ := in.do(t, http.MethodGet, "/api/v1/dags?namespace=intraday", in.admin, "")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 50*time.Millisecond)
	intraday := namespaceID(t, home, "intraday")
	writeAlice(t, home, intraday, "viewer")

	code, body := in.do(t, http.MethodPost, "/api/v1/api-keys", in.admin, `{"name":"alice-laptop","role":"viewer",`+
		`"allowedSurfaces":["rest_api"],"attributionClass":"user_owned","ownerUserId":"`+aliceID+`",`+
		`"workspaceAccess":{"all":false,"grants":[]},"namespaceGrants":[{"namespace":"intraday","role":"developer"}]}`)
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		Key    string `json:"key"`
		APIKey struct {
			ID string `json:"id"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	code, body = in.do(t, http.MethodGet, "/api/v1/dags/forecast?namespace=intraday", created.Key, "")
	require.Equal(t, http.StatusOK, code, body)
	code, body = in.do(t, http.MethodPost, "/api/v1/dags/forecast/start?namespace=intraday", created.Key, "{}")
	require.Equal(t, http.StatusForbidden, code, body)

	type grant struct {
		Namespace string `json:"namespace"`
		Role      string `json:"role"`
	}
	code, body = in.do(t, http.MethodGet, "/api/v1/api-keys/"+created.APIKey.ID, in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
	var got struct {
		APIKey struct {
			NamespaceGrants []grant `json:"namespaceGrants"`
			EffectiveAccess struct {
				NamespaceGrants []grant `json:"namespaceGrants"`
			} `json:"effectiveAccess"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	assert.Equal(t, []grant{{"intraday", "developer"}}, got.APIKey.NamespaceGrants, "the key's own access stays")
	assert.Equal(t, []grant{{"intraday", "viewer"}}, got.APIKey.EffectiveAccess.NamespaceGrants)

	writeAlice(t, home, intraday, "developer")
	code, body = in.do(t, http.MethodPost, "/api/v1/dags/forecast/start?namespace=intraday", created.Key, "{}")
	require.Equal(t, http.StatusOK, code, body)
}
