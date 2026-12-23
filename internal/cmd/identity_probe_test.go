// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const testIssuer = "https://dagu.example.com/oidc"

// newIdentityHome is newNamespacesHome with workload identity on and the issuer
// testIssuer.
func newIdentityHome(t *testing.T, namespaces bool) namespacesHome {
	t.Helper()
	h := newNamespacesHome(t, namespaces)
	h.configure(t, "experimental_workload_identity: true\nidentity:\n  issuer: "+testIssuer+"\n")
	return h
}

// configure adds text to the home's configuration file.
func (h namespacesHome) configure(t *testing.T, text string) {
	t.Helper()
	f, err := os.OpenFile(h.config, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// fakeVault is a Vault whose JWT auth method accepts every token, or refuses
// each and echoes it.
type fakeVault struct {
	refuse   bool
	requests []string
	token    string
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r.URL.Path)
	if r.URL.Path != "/v1/auth/jwt/login" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var login struct{ JWT string }
	_ = json.NewDecoder(r.Body).Decode(&login)
	f.token = login.JWT
	if f.refuse {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"errors":["claim \"sub\" does not match: `+login.JWT+`"]}`)
		return
	}
	_, _ = io.WriteString(w, `{"auth":{"client_token":"hvs.session-token","policies":["default","etl"]}}`)
}

func TestIdentityTestVault(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{}
	server := httptest.NewTLSServer(vault)
	defer server.Close()
	caCert := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	h := newIdentityHome(t, false)
	test := func() (string, string, error) {
		return h.runDagu(t, []*cobra.Command{Identity()}, "identity", "test", "vault",
			"--address", server.URL, "--role", "etl", "--audience", "vault", "--ca-cert", caCert, "--workspace", "ops")
	}

	stdout, _, err := test()
	require.NoError(t, err)
	assert.Regexp(t, `Issuer: +`+testIssuer+`\nSubject: +server:[0-9a-f-]+:namespace:ops:test:vault\nAudience: +vault\nAccepted as: +the role etl with the policies default, etl\n`, stdout)
	assert.Contains(t, stdout, "vault among its bound_audiences")
	assert.Equal(t, []string{"/v1/auth/jwt/login", "/v1/auth/token/revoke-self"}, vault.requests)
	require.NotEmpty(t, vault.token)
	assert.NotContains(t, stdout, vault.token)
	assert.NotContains(t, stdout, "hvs.session-token")

	// The key is new, so Vault may not have it yet.
	vault.refuse = true
	stdout, stderr, err := test()
	require.EqualError(t, err, "the test of vault failed")
	assert.Contains(t, stdout, `claim "sub" does not match`)
	assert.Contains(t, stdout, "may not have it yet")
	assert.NotContains(t, stdout+stderr, vault.token)
}

// The command mints a token in its own process, so it sends the key to Dagu
// Cloud itself. Without a license, what it tried is left for the server.
func TestIdentityTestSendsKeys(t *testing.T) {
	t.Parallel()
	h, stores, issuer := newCloudIdentityHome(t)
	stdout, _, err := h.runDagu(t, []*cobra.Command{Identity()}, "identity", "test", "oidc", "--audience=https://api.example")
	require.NoError(t, err)
	assert.Contains(t, stdout, issuer)
	uploader, err := stores.IdentityUploader(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, cloudconn.ErrNotConnected.Error(), uploader.Status(t.Context()).Error)
}

// newCloudIdentityHome returns a home whose server is pinned to its issuer at
// Dagu Cloud without being connected, with its stores and the issuer.
func newCloudIdentityHome(t *testing.T) (namespacesHome, *file.ServerStores, string) {
	t.Helper()
	h := newNamespacesHome(t, false)
	content, err := os.ReadFile(h.config)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(h.config, append(content, "experimental_workload_identity: true\n"...), 0o600))
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(h.home, "data")}})
	server, err := stores.IdentityServer()
	require.NoError(t, err)
	issuer, err := server.IssuerURL(identity.IssuerCloud)
	require.NoError(t, err)
	_, err = stores.IdentityKeyStore().PinIssuer(t.Context(), issuer)
	require.NoError(t, err)
	return h, stores, issuer
}

func TestIdentityTestNamespace(t *testing.T) {
	t.Parallel()
	const audience = "--audience=https://api.example"
	for name, tt := range map[string]struct {
		namespaces bool
		args       []string
		subject    string
		err        string
	}{
		"Default":               {false, nil, ":namespace:default:test:oidc\n", ""},
		"Workspace":             {false, []string{"--workspace=ops"}, ":namespace:ops:test:oidc\n", ""},
		"GlobalWorkspace":       {false, []string{"--workspace=global"}, ":namespace:default:test:oidc\n", ""},
		"InvalidWorkspace":      {false, []string{"--workspace=ops:dag"}, "", "invalid workspace name"},
		"UppercaseWorkspace":    {false, []string{"--workspace=Ops"}, "", `workspace "Ops" has uppercase letters`},
		"Namespace":             {true, []string{"--namespace=weather"}, ":namespace:weather:test:oidc\n", ""},
		"WorkspaceInNamespaces": {true, []string{"--workspace=ops"}, "", "--workspace is not used while namespaces are on"},
		"ServerScope":           {false, []string{"--scope=server"}, "Subject:   server:", ""},
		"InvalidScope":          {false, []string{"--scope=team"}, "", "--scope "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newIdentityHome(t, tt.namespaces)
			stdout, _, err := h.runDagu(t, []*cobra.Command{Identity()}, append([]string{"identity", "test", "oidc", audience}, tt.args...)...)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.Empty(t, stdout)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout, tt.subject)
			assert.Contains(t, stdout, "only the relying party")
		})
	}
}

// A failed test exits with an error after the claims, what the trust must
// hold, and the provider's words, whose control characters are dropped.
func TestConnectionTestIdentity(t *testing.T) {
	t.Parallel()
	tested := api.ConnectionTestResponse{
		Services: []api.ConnectionProbe{{Ok: true}},
		Identity: &api.ConnectionIdentityTest{
			Issuer: testIssuer, Subject: "server:1:namespace:ops:test:aws-prod", Audience: "sts.amazonaws.com",
			Trust: "The trust policy must accept it.", Principal: new("arn:aws:sts::111122223333:assumed-role/dagu-backup/test"), Notes: []string{"This sub names the test."},
		},
	}
	var out strings.Builder
	require.NoError(t, printIdentityTest(&out, "connection aws-prod", identityTestResult(&tested)))
	assert.Equal(t, `Issuer:       https://dagu.example.com/oidc
Subject:      server:1:namespace:ops:test:aws-prod
Audience:     sts.amazonaws.com
Accepted as:  arn:aws:sts::111122223333:assumed-role/dagu-backup/test

The trust policy must accept it.

This sub names the test.
`, out.String())

	out.Reset()
	tested.Identity.Principal = nil
	tested.Services = []api.ConnectionProbe{{Error: new("AccessDenied: \x1b[31mNot authorized")}}
	err := printIdentityTest(&out, "connection aws-prod", identityTestResult(&tested))
	require.EqualError(t, err, "the test of connection aws-prod failed")
	assert.Contains(t, out.String(), "AccessDenied: [31mNot authorized\n")
	assert.NotContains(t, out.String(), "Accepted as")
}
