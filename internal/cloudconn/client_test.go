// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudconn

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/license"
)

// A token request carries the server's credentials, and the provider,
// account, resource, scopes, and lifetime asked for.
func TestToken(t *testing.T) {
	t.Parallel()
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, tokenPath, r.URL.Path)
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"access_token":"ghs-1","expires_in":3600,"scopes":["contents:read"],"account":"acme","account_id":"42"}`))
	}))
	t.Cleanup(server.Close)

	token, err := newTestClient(server.URL).Token(t.Context(), TokenRequest{
		Provider: connection.ProviderGitHub, AccountID: "42", Resource: "acme/dags",
		Scopes: []string{"contents:read"}, MinTTL: 5 * time.Minute,
	})
	require.NoError(t, err)
	assert.Equal(t, Token{AccessToken: "ghs-1", ExpiresIn: 3600, Scopes: []string{"contents:read"}, Account: "acme", AccountID: "42"}, token)
	assert.Equal(t, map[string]any{
		"license_id": "lic-1", "server_id": "srv-1", "provider": "github", "account_id": "42",
		"resource": "acme/dags", "scopes": []any{"contents:read"}, "min_ttl": float64(300),
	}, got)
}

// Dagu Cloud gets the public members of each key and never a private one, and
// answers what it serves.
func TestPublishIdentityKeys(t *testing.T) {
	t.Parallel()
	now := time.Now()
	set, err := identity.NewKeySet(now)
	require.NoError(t, err)
	set, err = set.AddNext(now)
	require.NoError(t, err)

	var got struct {
		LicenseID string `json:"license_id"`
		ServerID  string `json:"server_id"`
		JWKS      struct {
			Keys []map[string]string `json:"keys"`
		} `json:"jwks"`
		Proof string `json:"proof"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v1/servers/identity/keys", r.URL.Path)
		assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		body := json.NewDecoder(r.Body)
		body.DisallowUnknownFields()
		require.NoError(t, body.Decode(&got))
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"issuer": "https://console.example/oidc/servers/srv-1", "jwks": got.JWKS}))
	}))
	t.Cleanup(server.Close)

	served, err := newTestClient(server.URL).PublishIdentityKeys(t.Context(), set.JWKS(now), "signed")
	require.NoError(t, err)
	assert.Equal(t, "signed", got.Proof)
	assert.Equal(t, IdentityIssuer{Issuer: "https://console.example/oidc/servers/srv-1", JWKS: set.JWKS(now)}, served)
	assert.Equal(t, "lic-1", got.LicenseID)
	assert.Equal(t, "srv-1", got.ServerID)
	require.Len(t, got.JWKS.Keys, 2)
	for i, key := range got.JWKS.Keys {
		assert.Equal(t, map[string]string{
			"kty": "RSA", "use": "sig", "alg": "RS256", "e": "AQAB", "kid": set[i].ID,
			"n": base64.RawURLEncoding.EncodeToString(set[i].Public.N.Bytes()),
		}, key)
	}
}

// A refusal keeps Dagu Cloud's code, message, and the page that fixes it,
// and a server without Dagu Cloud asks nothing.
func TestRefusal(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_connected","message":"no such GitHub account","connect_url":"https://console.dagu.sh/settings/github"}`))
	}))
	t.Cleanup(server.Close)

	_, err := newTestClient(server.URL).List(t.Context())
	refusal, ok := err.(*RefusalError)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, CodeNotConnected, refusal.Code)
	assert.True(t, refusal.AccountGone())
	assert.Contains(t, refusal.Error(), "https://console.dagu.sh/settings/github")

	_, err = New(nil).List(t.Context())
	assert.ErrorIs(t, err, ErrNotConnected)
}

// Dagu Cloud names the keys that can sign the proof it asks for.
func TestKeyProofRequired(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"key_proof_required","message":"a proof is required","connect_url":"https://console.dagu.sh/servers/act-1/settings","key_ids":["kid-1","kid-2"]}`))
	}))
	t.Cleanup(server.Close)

	_, err := newTestClient(server.URL).PublishIdentityKeys(t.Context(), identity.JWKS{}, "")
	require.Equal(t, &RefusalError{Status: http.StatusConflict, Code: CodeKeyProofRequired, Message: "a proof is required",
		ConnectURL: "https://console.dagu.sh/servers/act-1/settings", KeyIDs: []string{"kid-1", "kid-2"}}, err)
}

// A redirect fails the request, since following it would send the license's
// credentials to wherever it leads.
func TestFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		t.Errorf("credentials sent elsewhere: Authorization %q, body %s", r.Header.Get("Authorization"), body)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(elsewhere.Close)
	server := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusPermanentRedirect))
	t.Cleanup(server.Close)

	for name, ask := range map[string]func() error{
		"Account": func() error {
			_, err := newTestClient(server.URL).List(t.Context())
			return err
		},
		"License": func() error {
			_, err := license.NewCloudClient(server.URL).Heartbeat(t.Context(), license.HeartbeatRequest{HeartbeatSecret: "secret"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, ask(), http.StatusText(http.StatusPermanentRedirect))
		})
	}
}

// The repositories are listed page by page with a token that only lists
// them, up to MaxGitHubRepositories.
func TestGitHubRepositories(t *testing.T) {
	t.Parallel()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, []any{scopeMetadataRead}, body["scopes"])
		assert.NotContains(t, body, "resource")
		_, _ = w.Write([]byte(`{"access_token":"ghs-meta","expires_in":3600}`))
	}))
	t.Cleanup(cloud.Close)
	pages := 0
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer ghs-meta", r.Header.Get("Authorization"))
		pages++
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		listed := make([]Repository, githubPage)
		for i := range listed {
			listed[i] = Repository{FullName: fmt.Sprintf("acme/repo-%d-%d", page, i), DefaultBranch: "main"}
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"repositories": listed}))
	}))
	t.Cleanup(github.Close)

	client := newTestClient(cloud.URL)
	client.githubAPI = github.URL
	repositories, err := client.GitHubRepositories(t.Context(), "42")
	require.NoError(t, err)
	assert.Len(t, repositories, MaxGitHubRepositories)
	assert.Equal(t, MaxGitHubRepositories/githubPage, pages)
	assert.Equal(t, "acme/repo-1-0", repositories[0].FullName)
}

// Dagu Console's GitHub pages name the server's workspace, so that a
// session in another workspace is asked to switch first.
func TestGitHubPages(t *testing.T) {
	t.Parallel()
	client := New(func() (license.CloudCredentials, bool) {
		return license.CloudCredentials{CloudURL: "https://console.example/", WorkspaceID: "ws-1"}, true
	})
	assert.Equal(t, "https://console.example/settings/github?ws=ws-1", client.GitHubPage())
	assert.Equal(t, "https://console.example/settings/github/install?ws=ws-1", client.GitHubInstall())

	assert.Empty(t, New(func() (license.CloudCredentials, bool) {
		return license.CloudCredentials{}, false
	}).GitHubInstall(), "a server not connected to Dagu Cloud")
}

// The admin follows an account's configure URL as GitHub's page, so the
// list keeps it only on GitHub.
func TestListKeepsOnlyGitHubConfigureURLs(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"provider":"github","account":"acme","configure_url":"https://github.com/settings/installations/7"},` +
			`{"provider":"github","account":"script","configure_url":"javascript:alert(1)"},` +
			`{"provider":"github","account":"lookalike","configure_url":"https://github.com.example/settings"}]`))
	}))
	t.Cleanup(server.Close)

	accounts, err := newTestClient(server.URL).List(t.Context())
	require.NoError(t, err)
	var urls []string
	for _, account := range accounts {
		urls = append(urls, account.ConfigureURL)
	}
	assert.Equal(t, []string{"https://github.com/settings/installations/7", "", ""}, urls)
}

func newTestClient(cloudURL string) *Client {
	return New(func() (license.CloudCredentials, bool) {
		return license.CloudCredentials{CloudURL: cloudURL, LicenseID: "lic-1", ServerID: "srv-1", HeartbeatSecret: "secret"}, true
	})
}
