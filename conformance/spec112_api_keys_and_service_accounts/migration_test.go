// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec112_api_keys_and_service_accounts_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

const (
	keyID     = "6f1c2a4e-0d5b-4f7e-9a3c-2b8d7e6f5a41"
	keySecret = "dagu_conformanceUpgradedServiceAccountKey"
)

// writeUpgradedKey stores a service-account key as the release before
// service accounts did: no account exists, and the key's subject ID is
// derived from its ID.
func writeUpgradedKey(t *testing.T, home string) {
	t.Helper()
	writeKey(t, home, keyID, "deploy", "api_key:"+keyID, "ci-bot", keySecret)
}

// writeKey stores an operator service-account key with the given secret, of
// the account with the given ID and name.
func writeKey(t *testing.T, home, id, name, accountID, accountName, secret string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.MinCost)
	require.NoError(t, err)
	digest := sha256.Sum256([]byte("dagu-api-key:v1\x00" + secret))
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record, err := json.Marshal(map[string]any{
		"id":                   id,
		"name":                 name,
		"role":                 "operator",
		"allowed_surfaces":     []string{"rest_api"},
		"attribution_class":    "service_account",
		"service_account_id":   accountID,
		"service_account_name": accountName,
		"key_hash":             string(hash),
		"key_digest":           "sha256:v1:" + hex.EncodeToString(digest[:]),
		"key_prefix":           secret[:8],
		"created_at":           created,
		"updated_at":           created,
		"created_by":           "admin",
	})
	require.NoError(t, err)
	dir := filepath.Join(home, "data", "apikeys")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".json"), record, 0o600))
}

type instance struct {
	base  string
	admin string
}

// start runs a server on an install that holds the upgraded key, with env
// added to its environment, and signs in as admin.
func start(t *testing.T, env ...string) *instance {
	t.Helper()
	return startWith(t, nil, env...)
}

// startWith is start with seed, when set, also run on the install's home
// before the server starts.
func startWith(t *testing.T, seed func(home string), env ...string) *instance {
	t.Helper()
	home := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "dags"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(home, "dags", "hello.yaml"), []byte("steps:\n  - run: echo hello\n"), 0o600))
	writeUpgradedKey(t, home)
	if seed != nil {
		seed(home)
	}
	return serve(t, harness.NewRunner(t), append(serverEnv(home), env...), "start-all")
}

// serverEnv returns the environment of a server in home with built-in
// authentication and an admin.
func serverEnv(home string) []string {
	return []string{
		"DAGU_HOME=" + home,
		"DAGU_COORDINATOR_ENABLED=false",
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_TOKEN_SECRET=conformance-secret-conformance-secret",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass123",
	}
}

// serve starts command, a server command, with env, waits until it is
// healthy, and signs the admin in.
func serve(t *testing.T, dagu *harness.Runner, env []string, command string) *instance {
	t.Helper()
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, command, "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	t.Cleanup(server.Stop)
	in := &instance{base: fmt.Sprintf("http://127.0.0.1:%d", port)}
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		select {
		case <-server.Done():
			require.FailNowf(t, "the server exited", "%s", server.FailureOutput())
		default:
		}
		// A fresh home first migrates state to namespaces, and health answers
		// "migrating" until it is done.
		if code, body := in.do(t, http.MethodGet, "/api/v1/health", "", ""); code == http.StatusOK && strings.Contains(body, `"status":"healthy"`) {
			break
		}
		require.True(t, time.Now().Before(deadline), "the server did not become healthy")
		time.Sleep(100 * time.Millisecond)
	}
	// A server with namespaces on answers 503 until it has moved its state.
	var body string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var code int
		code, body = in.do(t, http.MethodPost, "/api/v1/auth/login", "", `{"username":"admin","password":"adminpass123"}`)
		assert.Equal(c, http.StatusOK, code, body)
	}, harness.WaitTimeout(t), 100*time.Millisecond)
	var login struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &login))
	in.admin = login.Token
	return in
}

func (in *instance) do(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, in.base+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

// TestUpgradedKeyKeepsSubject proves Spec 112 "Migration": a service-account
// key stored before service accounts keeps its subject ID, name, and access
// after the upgrade, and a run it starts records its subject.
func TestUpgradedKeyKeepsSubject(t *testing.T) {
	t.Parallel()
	in := start(t)

	code, body := in.do(t, http.MethodGet, "/api/v1/api-keys/"+keyID, in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
	var got struct {
		APIKey struct {
			Role               string `json:"role"`
			ServiceAccountID   string `json:"serviceAccountId"`
			ServiceAccountName string `json:"serviceAccountName"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	assert.Equal(t, "operator", got.APIKey.Role)
	assert.Equal(t, "api_key:"+keyID, got.APIKey.ServiceAccountID)
	assert.Equal(t, "ci-bot", got.APIKey.ServiceAccountName)

	code, body = in.do(t, http.MethodPost, "/api/v1/dags/hello/start", keySecret, "{}")
	require.Equal(t, http.StatusOK, code, body)
	var started struct {
		DagRunID string `json:"dagRunId"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &started))

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		code, body := in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+started.DagRunID, keySecret, "")
		if !assert.Equal(c, http.StatusOK, code, body) {
			return
		}
		var run struct {
			Details struct {
				TriggerActor string `json:"triggerActor"`
			} `json:"dagRunDetails"`
		}
		assert.NoError(c, json.Unmarshal([]byte(body), &run))
		assert.Equal(c, "ci-bot", run.Details.TriggerActor)
	}, harness.WaitTimeout(t), 200*time.Millisecond)
}
