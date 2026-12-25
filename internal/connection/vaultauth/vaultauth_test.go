// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package vaultauth_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/vaultauth"
)

const (
	testJWT        = "header.payload.signature"
	testVaultToken = "hvs.session-token"
)

// loggedIn is Vault's answer to a login.
const loggedIn = `{"auth": {"client_token": "` + testVaultToken + `", "policies": ["default", "etl"], "lease_duration": 900}}`

// request is a request that a fake Vault got.
type request struct {
	path, token, namespace string
	body                   map[string]string
}

// fakeVault answers each path with its status and body, and records the
// requests.
type fakeVault struct {
	answers  map[string]answer
	requests []request
}

type answer struct {
	status int
	body   string
}

func (v *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	got := request{
		path:      r.URL.Path,
		token:     r.Header.Get("X-Vault-Token"),
		namespace: r.Header.Get("X-Vault-Namespace"),
	}
	if content, _ := io.ReadAll(r.Body); len(content) > 0 {
		_ = json.Unmarshal(content, &got.body)
	}
	v.requests = append(v.requests, got)

	reply, ok := v.answers[r.URL.Path]
	if r.Header.Get("X-Vault-Wrap-TTL") != "" {
		reply = answer{status: http.StatusOK, body: `{"wrap_info": {"token": "hvs.wrapping", "ttl": 60}}`}
	} else if !ok {
		reply = answer{status: http.StatusNotFound, body: `{"errors": []}`}
	}
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body)
}

func TestLoginAndRevoke(t *testing.T) {
	vault := &fakeVault{answers: map[string]answer{
		"/v1/auth/ci/jwt/login":      {http.StatusOK, loggedIn},
		"/v1/auth/token/revoke-self": {http.StatusNoContent, ""},
	}}
	server := httptest.NewServer(vault)
	defer server.Close()
	// The process's own Vault settings name another server and namespace, and
	// ask Vault to wrap its answers.
	t.Setenv("VAULT_ADDR", "http://127.0.0.1:1")
	t.Setenv("VAULT_AGENT_ADDR", "http://127.0.0.1:1")
	t.Setenv("VAULT_NAMESPACE", "inherited")
	t.Setenv("VAULT_TOKEN", "inherited")
	t.Setenv("VAULT_WRAP_TTL", "60")

	target := vaultauth.Target{Address: server.URL, Mount: "ci/jwt/", Role: "etl", Namespace: "team"}
	session, err := vaultauth.Login(t.Context(), target, testJWT)
	require.NoError(t, err)
	assert.Equal(t, testVaultToken, session.Token())
	assert.Equal(t, []string{"default", "etl"}, session.Policies())
	require.NoError(t, session.Revoke(t.Context()))

	assert.Equal(t, []request{
		{path: "/v1/auth/ci/jwt/login", namespace: "team", body: map[string]string{"role": "etl", "jwt": testJWT}},
		{path: "/v1/auth/token/revoke-self", token: testVaultToken, namespace: "team"},
	}, vault.requests)
}

func TestLoginRootNamespace(t *testing.T) {
	vault := &fakeVault{answers: map[string]answer{"/v1/auth/jwt/login": {http.StatusOK, loggedIn}}}
	server := httptest.NewServer(vault)
	defer server.Close()
	t.Setenv("VAULT_NAMESPACE", "inherited")

	_, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}, testJWT)
	require.NoError(t, err)
	require.Len(t, vault.requests, 1)
	assert.Empty(t, vault.requests[0].namespace)
}

func TestLoginCACert(t *testing.T) {
	server := httptest.NewTLSServer(&fakeVault{answers: map[string]answer{
		"/v1/auth/jwt/login": {http.StatusOK, loggedIn},
	}})
	defer server.Close()

	target := vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl", CACert: writeCACert(t, server)}
	_, err := vaultauth.Login(t.Context(), target, testJWT)
	require.NoError(t, err)

	target.CACert = filepath.Join(t.TempDir(), "missing.pem")
	_, err = vaultauth.Login(t.Context(), target, testJWT)
	require.ErrorContains(t, err, "CA certificate")
}

// VAULT_SKIP_VERIFY of the process does not send the token to a server whose
// certificate does not match.
func TestLoginVerifiesServer(t *testing.T) {
	vault := &fakeVault{answers: map[string]answer{"/v1/auth/jwt/login": {http.StatusOK, loggedIn}}}
	server := httptest.NewTLSServer(vault)
	defer server.Close()
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	t.Setenv("VAULT_SKIP_VERIFY", "true")
	t.Setenv("VAULT_MAX_RETRIES", "0")

	target := vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}
	_, err := vaultauth.Login(t.Context(), target, testJWT)
	require.ErrorContains(t, err, "certificate")

	// The certificate names 127.0.0.1, not localhost.
	target.Address = strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	target.CACert = writeCACert(t, server)
	_, err = vaultauth.Login(t.Context(), target, testJWT)
	require.ErrorContains(t, err, "certificate")
	assert.Empty(t, vault.requests)
}

// A server reached over HTTPS cannot redirect the token to plain HTTP.
func TestLoginRefusesDowngrade(t *testing.T) {
	t.Parallel()

	vault := &fakeVault{answers: map[string]answer{"/v1/auth/jwt/login": {http.StatusOK, loggedIn}}}
	plain := httptest.NewServer(vault)
	defer plain.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	target := vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl", CACert: writeCACert(t, server)}
	_, err := vaultauth.Login(t.Context(), target, testJWT)
	require.ErrorContains(t, err, "downgrade")
	assert.Empty(t, vault.requests)
}

func TestLoginErrors(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		reply answer
		want  string
	}{
		{
			name:  "VaultMessage",
			reply: answer{http.StatusBadRequest, `{"errors": ["error validating token: invalid subject (sub) claim"]}`},
			want: `vault login to role "etl" at auth/jwt/login: 400: ` +
				`error validating token: invalid subject (sub) claim`,
		},
		{
			name:  "SeveralLines",
			reply: answer{http.StatusForbidden, `{"errors": ["1 error occurred:\n\t* permission denied\n\n"]}`},
			want:  `vault login to role "etl" at auth/jwt/login: 403: 1 error occurred: * permission denied`,
		},
		{
			name:  "SeveralLinesWithData",
			reply: answer{http.StatusOK, `{"errors": ["first\nsecond"], "extra": true}`},
			want:  `vault login to role "etl" at auth/jwt/login: 200: first second`,
		},
		{
			name:  "NoMessage",
			reply: answer{http.StatusNotFound, `{"errors": []}`},
			want:  `vault login to role "etl" at auth/jwt/login: 404: Not Found`,
		},
		{
			name:  "EchoedToken",
			reply: answer{http.StatusForbidden, `{"errors": ["cannot parse ` + testJWT + `"]}`},
			want:  `vault login to role "etl" at auth/jwt/login: 403: cannot parse *******`,
		},
		{
			name:  "NotVault",
			reply: answer{http.StatusForbidden, "<html>blocked " + testJWT + "</html>"},
			want:  `vault login to role "etl" at auth/jwt/login: 403: the answer is not one of Vault`,
		},
		{
			name:  "NoToken",
			reply: answer{http.StatusOK, `{"auth": {"client_token": "", "mfa_requirement": {"mfa_request_id": "1"}}}`},
			want:  `vault login to role "etl" at auth/jwt/login: 200: the server returned no token`,
		},
		{
			name:  "RedirectNotFollowed",
			reply: answer{http.StatusSeeOther, ""},
			want:  `vault login to role "etl" at auth/jwt/login: 303: the server returned no token`,
		},
		{
			name:  "NotFoundPage",
			reply: answer{http.StatusNotFound, "<html></html>"},
			want: `vault login to role "etl" at auth/jwt/login: 404: ` +
				`invalid character '<' looking for beginning of value`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(&fakeVault{answers: map[string]answer{"/v1/auth/jwt/login": tt.reply}})
			defer server.Close()

			_, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}, testJWT)
			require.EqualError(t, err, tt.want)
		})
	}
}

// An error page of a proxy does not fill the step's log and status.
func TestLoginErrorIsBounded(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(&fakeVault{answers: map[string]answer{
		"/v1/auth/jwt/login": {http.StatusForbidden, strings.Repeat("x", 1<<20)},
	}})
	defer server.Close()

	_, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}, testJWT)
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 4096)
}

func TestLoginCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := vaultauth.Login(ctx, vaultauth.Target{Address: "http://127.0.0.1:1", Mount: "jwt", Role: "etl"}, testJWT)
	require.ErrorIs(t, err, context.Canceled)
}

func TestRead(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "inherited")
	t.Setenv("VAULT_NAMESPACE", "inherited")
	t.Setenv("VAULT_DISABLE_REDIRECTS", "true")
	vault := &fakeVault{answers: map[string]answer{
		"/v1/auth/jwt/login": {http.StatusOK, loggedIn},
		"/v1/kv/data/db":     {http.StatusOK, `{"data": {"password": "s3cret"}}`},
		"/v1/kv/data/denied": {http.StatusForbidden, `{"errors": ["permission denied", "bad ` + testVaultToken + `"]}`},
		"/v1/kv/data/moved":  {http.StatusTemporaryRedirect, ""},
		"/v1/database/creds": {http.StatusOK, `{"lease_id": "database/creds/1", "data": {"password": "s3cret"}}`},
	}}
	server := httptest.NewServer(vault)
	defer server.Close()
	session, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl", Namespace: "team"}, testJWT)
	require.NoError(t, err)

	data, err := session.Read(t.Context(), "kv/data/db")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"password": "s3cret"}, data)
	assert.Equal(t, request{path: "/v1/kv/data/db", token: testVaultToken, namespace: "team"}, vault.requests[1])

	data, err = session.Read(t.Context(), "kv/data/missing")
	require.NoError(t, err)
	assert.Nil(t, data)

	_, err = session.Read(t.Context(), "kv/data/denied")
	require.EqualError(t, err, "vault read of kv/data/denied: 403: permission denied; bad *******")
	_, err = session.Read(t.Context(), "kv/data/moved")
	require.EqualError(t, err, "vault read of kv/data/moved: 307: Temporary Redirect")
	_, err = session.Read(t.Context(), "database/creds")
	require.ErrorContains(t, err, "vault read of database/creds: 200: the secret is leased")
	assert.NotContains(t, err.Error(), "s3cret")
}

func TestRevokeError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(&fakeVault{answers: map[string]answer{
		"/v1/auth/jwt/login":         {http.StatusOK, loggedIn},
		"/v1/auth/token/revoke-self": {http.StatusForbidden, `{"errors": ["permission denied", "bad ` + testVaultToken + `"]}`},
	}})
	defer server.Close()

	session, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}, testJWT)
	require.NoError(t, err)
	require.EqualError(t, session.Revoke(t.Context()), "vault token revocation: 403: permission denied; bad *******")
}

// A server that redirects the revocation has not done it.
func TestRevokeRedirected(t *testing.T) {
	server := httptest.NewServer(&fakeVault{answers: map[string]answer{
		"/v1/auth/jwt/login":         {http.StatusOK, loggedIn},
		"/v1/auth/token/revoke-self": {http.StatusTemporaryRedirect, ""},
	}})
	defer server.Close()
	t.Setenv("VAULT_DISABLE_REDIRECTS", "true")

	session, err := vaultauth.Login(t.Context(), vaultauth.Target{Address: server.URL, Mount: "jwt", Role: "etl"}, testJWT)
	require.NoError(t, err)
	require.EqualError(t, session.Revoke(t.Context()), "vault token revocation: 307: Temporary Redirect")
}

// writeCACert writes the certificate of server to a file and returns its path.
func writeCACert(t *testing.T, server *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: server.Certificate().Raw,
	}), 0o600))
	return path
}
