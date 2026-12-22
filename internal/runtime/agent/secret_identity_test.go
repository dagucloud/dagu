// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	identityToken   = "identity-token-xyz123"
	identitySession = "vault-session-xyz123"
	identitySecret  = "db-password-xyz123"
)

// identitySource answers identityToken for target.
type identitySource struct{ target ir.IdentityTarget }

func (s identitySource) Token(_ context.Context, req identity.TokenRequest) (*identity.Token, error) {
	if req != (identity.TokenRequest{Provider: "vault"}) {
		return nil, fmt.Errorf("unexpected request %+v", req)
	}
	return &identity.Token{
		Value: identityToken, Issuer: "https://dagu.example.com/oidc", Subject: "server:1:namespace:default:dag:etl", Audience: "vault", Target: s.target,
	}, nil
}

// startIdentityVault starts a Vault server that accepts identityToken unless
// refuse is set, and returns its address and the file of its certificate. An
// error of the server echoes the token.
func startIdentityVault(t *testing.T, refuse bool) (address, caCert string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := `{"data": {"data": {"password": "` + identitySecret + `"}}}`
		switch {
		case r.URL.Path == "/v1/auth/jwt/login" && refuse:
			w.WriteHeader(http.StatusForbidden)
			answer = `{"errors": ["invalid subject in ` + identityToken + `"]}`
		case r.URL.Path == "/v1/auth/jwt/login":
			answer = `{"auth": {"client_token": "` + identitySession + `"}}`
		case r.Header.Get("X-Vault-Token") != identitySession:
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/v1/auth/token/revoke-self":
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	caCert = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	return server.URL, caCert
}

// A run reads its secrets with the identity of the DAG, and nothing that the
// run leaves holds the token, the credentials that it was traded for, or the
// secret (Spec 116, "Secrets").
func TestAgentReadsSecretWithIdentity(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step uses a POSIX shell")
	}

	for _, tt := range []struct {
		name   string
		refuse bool
	}{{"Accepted", false}, {"Refused", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			address, caCert := startIdentityVault(t, tt.refuse)
			th := test.Setup(t, test.WithCaptureLoggingOutput(), test.WithConfigMutator(func(cfg *config.Config) {
				cfg.WorkloadIdentityEnabled = true
			}))
			dag := th.DAG(t, fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
steps:
  - name: main
    identity: false
    run: echo "password ${DB_PASSWORD}"
    output: RESPONSE
`, address, caCert))
			a := dag.Agent(test.WithAgentOptions(agent.Options{IdentitySource: identitySource{*dag.Identities[0].Target}}))

			if tt.refuse {
				a.RunError(t)
				status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
				require.NoError(t, err)
				assert.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
				assert.Contains(t, status.Error, "403: invalid subject in *******")
				assert.Contains(t, status.Error, "bound_subject server:1:namespace:default:dag:etl")
			} else {
				a.RunSuccess(t)
				assert.Contains(t, dag.ReadOutputs(t)["response"], "password *******")
			}

			records := map[string]string{"log": th.LoggingOutput.String()}
			home := filepath.Dir(th.Config.Paths.DataDir)
			require.NoError(t, filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || !entry.Type().IsRegular() {
					return err
				}
				content, err := os.ReadFile(path) //nolint:gosec // a file of the test's own run
				records[path] = string(content)
				return err
			}))
			require.Greater(t, len(records), 2, "the run leaves files")
			for name, content := range records {
				for _, secret := range []string{identityToken, identitySession, identitySecret} {
					assert.NotContains(t, content, secret, name)
				}
			}
		})
	}
}
