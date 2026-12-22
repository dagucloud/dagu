// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// identityVault is a Vault server that takes every identity token and keeps
// it.
type identityVault struct {
	address, caCert string

	mu     sync.Mutex
	tokens []string
}

func newIdentityVault(t *testing.T, secret string) *identityVault {
	t.Helper()
	v := &identityVault{caCert: filepath.Join(t.TempDir(), "ca.pem")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/jwt/login":
			var login struct {
				JWT string `json:"jwt"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&login))
			v.mu.Lock()
			v.tokens = append(v.tokens, login.JWT)
			v.mu.Unlock()
			_, _ = io.WriteString(w, `{"auth": {"client_token": "vault-session"}}`)
		case "/v1/auth/token/revoke-self":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `{"data": {"data": {"password": "`+secret+`"}}}`)
		}
	}))
	t.Cleanup(server.Close)
	v.address = server.URL
	require.NoError(t, os.WriteFile(v.caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	return v
}

// A run on a worker reads its secret with an identity whose token the
// coordinator signs, and so does a child DAG in the same process. Each token
// names the DAG that uses it and the root run, and no file of the server or
// the worker holds a token (Spec 116, "Tokens on Workers").
func TestIdentity_SecretsOnWorker(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("uses POSIX shell steps")
	}
	const secret = "db-password-xyz123"
	vault := newIdentityVault(t, secret)
	reading := fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
`, vault.address, vault.caCert)
	f := newTestFixture(t, reading+`
worker_selector:
  test: "true"
steps:
  - name: read
    run: test "$DB_PASSWORD" = `+secret+`
    identity: false
  - name: child
    action: dag.run
    with: {dag: identity-child}
`, withLogPersistence(), withIsolatedWorker(), withConfigMutator(func(c *config.Config) {
		c.WorkloadIdentityEnabled = true
		c.Identity.PublicURL = "https://dagu.example.com"
	}))
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "identity-child", []byte(reading+`
steps:
  - name: read
    run: test "$DB_PASSWORD" = `+secret+`
    identity: false
`))

	_, err := f.dispatchDirect(executor.WithSourceFile(f.dagWrapper.SourceFile))
	require.NoError(t, err)
	status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
	require.Equal(t, ir.Succeeded, status.Status, status.Error)

	vault.mu.Lock()
	defer vault.mu.Unlock()
	require.Len(t, vault.tokens, 2)
	childRunID := status.Nodes[1].SubRuns[0].DAGRunID
	for i, want := range []struct{ dag, runID string }{{status.Name, status.DAGRunID}, {"identity-child", childRunID}} {
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(vault.tokens[i], claims)
		require.NoError(t, err)
		assert.Equal(t, "https://dagu.example.com/oidc", claims["iss"])
		assert.Equal(t, fmt.Sprintf("server:%s:namespace:default:dag:%s", claims["server_id"], want.dag), claims["sub"])
		assert.Equal(t, want.runID, claims["run_id"])
		assert.Equal(t, status.DAGRunID, claims["root_run_id"])
		assert.Equal(t, "dag:"+status.Name, claims["root_dag"])
	}

	require.NotEmpty(t, f.workerDataDirs)
	files := 0
	for _, dir := range append([]string{filepath.Dir(f.coord.Config.Paths.DataDir), f.logDir()}, f.workerDataDirs...) {
		require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			content, err := os.ReadFile(path) //nolint:gosec // a file of the test's own run
			files++
			for _, token := range vault.tokens {
				assert.NotContains(t, string(content), token, path)
			}
			return err
		}))
	}
	require.Positive(t, files)
}
