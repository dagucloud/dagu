// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const createBackup = `{"name":"backup-s3","provider":"aws",` +
	`"identity":{"roleArn":"arn:aws:iam::111122223333:role/dagu-backup","region":"us-east-1"}}`

// server is the REST API of a running dagu server.
type server struct{ api string }

// startServer starts a server without authentication, with env added to its
// environment, and waits until it is healthy.
func startServer(t *testing.T, env ...string) server {
	t.Helper()
	return startService(t, "server", env...)
}

// startService is startServer for another command that serves the API.
func startService(t *testing.T, command string, env ...string) server {
	t.Helper()
	port := harness.FreePort(t)
	env = append([]string{"DAGU_HOME=" + t.TempDir(), "DAGU_AUTH_MODE=none"}, env...)
	process := harness.NewRunner(t).StartWithEnv(env, command, "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	t.Cleanup(process.Stop)
	s := server{api: fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)}
	require.Eventually(t, func() bool {
		resp, err := http.Get(s.api + "/health")
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode == http.StatusOK
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the server did not become healthy")
	return s
}

// do sends a request and returns the status and body of its answer.
func (s server) do(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.api+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

type identityConnection struct {
	Provider string            `json:"provider"`
	Grant    string            `json:"grant"`
	Status   string            `json:"status"`
	Identity map[string]string `json:"identity"`
}

func parseConnection(t *testing.T, body string) identityConnection {
	t.Helper()
	var conn identityConnection
	require.NoError(t, json.Unmarshal([]byte(body), &conn), body)
	return conn
}

// Spec 116 "REST API": an identity connection is connected once created, a
// PATCH replaces its settings as a whole, and a refused setting is named as
// the request names it.
func TestIdentityConnections(t *testing.T) {
	t.Parallel()
	s := startServer(t, "DAGU_EXPERIMENTAL_WORKLOAD_IDENTITY=true")

	code, body := s.do(t, http.MethodPost, "/connections", createBackup)
	require.Equal(t, http.StatusCreated, code, body)
	code, body = s.do(t, http.MethodGet, "/connections/backup-s3", "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, identityConnection{
		Provider: "aws", Grant: "workload_identity", Status: "connected",
		Identity: map[string]string{"roleArn": "arn:aws:iam::111122223333:role/dagu-backup", "region": "us-east-1"},
	}, parseConnection(t, body))

	restore := map[string]string{"roleArn": "arn:aws:iam::111122223333:role/dagu-restore", "scope": "namespace"}
	code, body = s.do(t, http.MethodPatch, "/connections/backup-s3",
		`{"identity":{"roleArn":"arn:aws:iam::111122223333:role/dagu-restore","scope":"namespace"}}`)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, restore, parseConnection(t, body).Identity)

	for _, refused := range []struct{ body, message string }{
		{`{"name":"x","provider":"aws","identity":{}}`, "identity.roleArn is required"},
		{`{"name":"x","provider":"gcp","identity":{"roleArn":"a"}}`, "identity.roleArn is a setting of aws, not of gcp"},
		{
			`{"name":"x","provider":"vault","identity":{"address":"http://vault.example:8200","role":"etl","audience":"vault"}}`,
			"identity.address must be an absolute https URL",
		},
		{
			`{"name":"x","provider":"oidc","allowTokenExport":true,"identity":{"audience":"https://api.example"}}`,
			"an identity connection has no token to export",
		},
	} {
		code, body = s.do(t, http.MethodPost, "/connections", refused.body)
		assert.Equal(t, http.StatusBadRequest, code, body)
		assert.Contains(t, body, refused.message)
	}

	code, body = s.do(t, http.MethodGet, "/connections/backup-s3", "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, restore, parseConnection(t, body).Identity)
}

// Without the development switch, a server refuses the identity providers and
// does not list them.
func TestIdentityConnectionsOff(t *testing.T) {
	t.Parallel()
	s := startServer(t)

	code, body := s.do(t, http.MethodPost, "/connections", createBackup)
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body, "The provider aws is not supported by this server")
	code, body = s.do(t, http.MethodGet, "/connection-providers", "")
	require.Equal(t, http.StatusOK, code, body)
	assert.NotContains(t, body, "identityFields")
}
