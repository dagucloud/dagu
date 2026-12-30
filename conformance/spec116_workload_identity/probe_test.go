// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

const vaultToken = "hvs.conformance-session"

// vault is a Vault server whose JWT auth method accepts the tokens of one
// subject.
type vault struct {
	url string
	// caCert is the file of the CA that signed the server's certificate.
	caCert string

	mu       sync.Mutex
	subject  string
	tokens   []string
	requests []string
}

func newVault(t *testing.T) *vault {
	t.Helper()
	v := &vault{caCert: filepath.Join(t.TempDir(), "ca.pem")}
	ca := harness.NewTestCA(t, "Vault CA")
	require.NoError(t, os.WriteFile(v.caCert, []byte(ca.PEM()), 0o600))
	cert, key := ca.Issue(t, "vault", x509.ExtKeyUsageServerAuth, "127.0.0.1")
	server := httptest.NewUnstartedServer(v)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	v.url = server.URL
	return v
}

func (v *vault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.requests = append(v.requests, r.URL.Path)
	switch r.URL.Path {
	case "/v1/auth/jwt/login":
		var login struct{ JWT, Role string }
		_ = json.NewDecoder(r.Body).Decode(&login)
		v.tokens = append(v.tokens, login.JWT)
		if claimsOf(login.JWT)["sub"] != v.subject {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"errors":["error validating claims: sub claim does not match bound subject"]}`)
			return
		}
		_, _ = io.WriteString(w, `{"auth":{"client_token":"`+vaultToken+`","policies":["default","`+login.Role+`"]}}`)
	case "/v1/auth/token/revoke-self":
		w.WriteHeader(http.StatusNoContent)
	case "/v1/kv/data/db":
		_, _ = io.WriteString(w, `{"data":{"data":{"password":"db-password"}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// accept makes v accept the tokens of subject alone.
func (v *vault) accept(subject string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.subject = subject
}

// received returns the tokens and the paths that v got since the last call.
func (v *vault) received() (tokens, requests []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	tokens, requests = v.tokens, v.requests
	v.tokens, v.requests = nil, nil
	return tokens, requests
}

// claimsOf returns the claims of token, unverified, or nil.
func claimsOf(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	_ = json.Unmarshal(data, &claims)
	return claims
}

// subjectIn returns the sub that a test's output names.
func subjectIn(t *testing.T, stdout string) string {
	t.Helper()
	for line := range strings.Lines(stdout) {
		if subject, ok := strings.CutPrefix(line, "Subject:"); ok {
			return strings.TrimSpace(subject)
		}
	}
	require.Fail(t, "the output names no subject", stdout)
	return ""
}

// expectStdout fails when result's stdout lacks one of parts.
func expectStdout(t *testing.T, result *harness.Result, parts ...string) {
	t.Helper()
	for _, part := range parts {
		assert.Contains(t, result.Stdout(), part)
	}
}

// expectNoSecret fails when result holds a token of tokens or the Vault token.
func expectNoSecret(t *testing.T, result *harness.Result, tokens []string) {
	t.Helper()
	require.Len(t, tokens, 1)
	for _, secret := range append(tokens, vaultToken) {
		assert.NotContains(t, result.Stdout()+result.Stderr(), secret)
	}
}

// Spec 116 "Connection Commands": the CLI adds, shows and changes an identity
// connection, and names the commands that set it up and test it.
func TestConnectionCommands(t *testing.T) {
	t.Parallel()
	s := newIssuerServer(t)
	s.start(t)
	connection := func(args ...string) *harness.Result {
		return s.runner.RunWithEnv(s.env, append([]string{"connection"}, args...)...)
	}

	added := connection("add", "vault", "warehouse", "--address", "https://vault.example.com", "--role", "etl", "--audience", "vault")
	added.ExpectExitCode(0)
	expectStdout(t, added, "identity: warehouse", "dagu identity setup <dag>")
	expectStdout(t, connection("show", "warehouse"), "https://vault.example.com", "etl")

	updated := connection("update", "warehouse", "--role", "loader")
	updated.ExpectExitCode(0)
	expectStdout(t, updated, "https://vault.example.com", "loader", "dagu identity setup <dag> --identity warehouse")
	expectStdout(t, connection("show", "warehouse"), "https://vault.example.com", "loader")
	unchanged := connection("update", "warehouse")
	unchanged.ExpectNonZeroExitCode()
	unchanged.ExpectStderrContains("Usage: dagu connection update <name>")

	for _, command := range []string{"test", "reconnect", "rotate"} {
		result := connection(command, "warehouse")
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains("dagu identity test <dag> --identity warehouse")
	}
	removed := connection("remove", "warehouse", "--yes")
	removed.ExpectExitCode(0)
	expectStdout(t, removed, "The trust at the provider stays")
}
