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

	"github.com/dagucloud/dagu/v2/conformance/harness"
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

// Spec 116 "Testing an Identity": dagu identity test needs no server and no
// DAG. A refusal names the sub that the trust must hold, and once the trust
// holds it, the login is accepted and its Vault token revoked.
func TestIdentityTest(t *testing.T) {
	t.Parallel()
	s, v := newIssuerServer(t), newVault(t)
	s.env = append(s.env, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	args := []string{"test", "vault", "--address", v.url, "--ca-cert", v.caCert, "--role", "etl", "--audience", "vault"}

	refused := s.identity(args...)
	refused.ExpectNonZeroExitCode()
	expectStdout(t, refused, "sub claim does not match bound subject", "bound_subject", "A new key can take up to an hour to be accepted")
	tokens, requests := v.received()
	expectNoSecret(t, refused, tokens)
	assert.Equal(t, []string{"/v1/auth/jwt/login"}, requests)
	claims := claimsOf(tokens[0])
	assert.Equal(t, []any{staticIssuer, "vault", "test", "vault"}, []any{claims["iss"], claims["aud"], claims["dag_source"], claims["identity"]})

	v.accept(subjectIn(t, refused.Stdout()))
	accepted := s.identity(args...)
	accepted.ExpectExitCode(0)
	expectStdout(t, accepted, staticIssuer, "the role etl with the policies default, etl")
	tokens, requests = v.received()
	expectNoSecret(t, accepted, tokens)
	assert.Equal(t, []string{"/v1/auth/jwt/login", "/v1/auth/token/revoke-self"}, requests)

	oidc := s.identity("test", "oidc", "--audience", "https://api.example", "--scope", "server")
	oidc.ExpectExitCode(0)
	expectStdout(t, oidc, "https://api.example", "only the relying party")
	invalid := s.identity("test", "vault", "--address", "http://vault.example", "--role", "etl", "--audience", "vault")
	invalid.ExpectNonZeroExitCode()
	invalid.ExpectStderrContains("--address must be an absolute https URL")
}

// Spec 116 "Connection Commands" and "Testing an Identity": the CLI adds and
// shows an identity connection, and the server tests it.
func TestConnectionCommands(t *testing.T) {
	t.Parallel()
	s, v := newIssuerServer(t), newVault(t)
	s.env = append(s.env, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	s.start(t)
	connection := func(args ...string) *harness.Result {
		return s.runner.RunWithEnv(s.env, append([]string{"connection"}, args...)...)
	}

	connection("add", "vault", "warehouse", "--address", v.url, "--ca-cert", v.caCert, "--role", "etl", "--audience", "vault").ExpectExitCode(0)
	expectStdout(t, connection("show", "warehouse"), v.url, "etl")

	refused := connection("test", "warehouse")
	refused.ExpectNonZeroExitCode()
	expectStdout(t, refused, ":test:warehouse", "sub claim does not match bound subject")
	tokens, _ := v.received()
	expectNoSecret(t, refused, tokens)
	v.accept(subjectIn(t, refused.Stdout()))
	code, body := s.do(t, http.MethodPost, "/connections/warehouse/test", "")
	require.Equal(t, http.StatusOK, code, body)
	var tested struct {
		Services []struct{ Ok bool }
		Identity struct{ Issuer, Subject, Audience, Principal string }
	}
	require.NoError(t, json.Unmarshal([]byte(body), &tested))
	require.Len(t, tested.Services, 1)
	assert.True(t, tested.Services[0].Ok)
	assert.Equal(t, staticIssuer, tested.Identity.Issuer)
	assert.Equal(t, "the role etl with the policies default, etl", tested.Identity.Principal)
	tokens, requests := v.received()
	require.Len(t, tokens, 1)
	assert.NotContains(t, body, tokens[0])
	assert.NotContains(t, body, vaultToken)
	assert.Equal(t, []string{"/v1/auth/jwt/login", "/v1/auth/token/revoke-self"}, requests)

	for _, refusal := range [][]string{{"reconnect", "warehouse"}, {"rotate", "warehouse"}} {
		result := connection(refusal...)
		result.ExpectNonZeroExitCode()
		result.ExpectStderrContains("dagu connection test warehouse")
	}
	removed := connection("remove", "warehouse", "--yes")
	removed.ExpectExitCode(0)
	expectStdout(t, removed, "The trust at the provider stays")
}
