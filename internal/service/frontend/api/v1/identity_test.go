// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

func withIdentity(cfg *config.Config) {
	cfg.WorkloadIdentityEnabled = true
	cfg.Identity.PublicURL = "https://dagu.example.com/ops"
}

// createIdentityKeys creates the server's key set, as the first token does in
// the process of a run.
func createIdentityKeys(t *testing.T, server test.Server) {
	t.Helper()
	_, err := identity.EnsureKeys(t.Context(), file.NewServerStores(server.Config).IdentityKeyStore(), time.Now())
	require.NoError(t, err)
}

func identityKeyStates(status api.IdentityStatus) []api.IdentityKeyState {
	states := make([]api.IdentityKeyState, len(status.Keys))
	for i, key := range status.Keys {
		states[i] = key.State
	}
	return states
}

func TestIdentityRotate(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, withIdentity)
	admin := getAdminToken(t, server)
	rotate := func(activate, now bool, status int) *test.Response {
		return server.Client().Post("/api/v1/identity/rotate", map[string]bool{"activate": activate, "now": now}).
			WithBearerToken(admin).ExpectStatus(status).Send(t)
	}

	developer := createAPIKeyForRole(t, server, admin, "developer", api.UserRoleDeveloper)
	server.Client().Get("/api/v1/identity").ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Get("/api/v1/identity").WithBearerToken(developer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/identity/rotate", map[string]bool{}).WithBearerToken(developer).
		ExpectStatus(http.StatusForbidden).Send(t)

	rotate(false, false, http.StatusConflict)
	createIdentityKeys(t, server)
	var before api.IdentityStatus
	server.Client().Get("/api/v1/identity").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &before)
	assert.NotEmpty(t, before.ServerId)
	assert.Equal(t, new("https://dagu.example.com/ops/oidc"), before.Issuer)
	assert.Equal(t, new(api.IdentityIssuerSourceServer), before.IssuerSource)
	assert.False(t, before.IssuerPinned)
	assert.Nil(t, before.Error)
	assert.Contains(t, before.TrustBoundary, "DAG authors can mint a token with any sub")
	assert.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent}, identityKeyStates(before))

	var added api.IdentityStatus
	rotate(false, false, http.StatusOK).Unmarshal(t, &added)
	require.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent, api.IdentityKeyStateNext}, identityKeyStates(added))
	next := added.Keys[1]
	require.NotNil(t, next.ActivatableAt)
	assert.Equal(t, next.CreatedAt.Add(time.Hour), *next.ActivatableAt)

	rotate(false, true, http.StatusBadRequest)
	refused := rotate(true, false, http.StatusConflict)
	assert.Contains(t, refused.Body, next.ActivatableAt.UTC().Format(time.RFC3339))

	var replaced api.IdentityStatus
	rotate(true, true, http.StatusOK).Unmarshal(t, &replaced)
	require.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent}, identityKeyStates(replaced))
	assert.NotContains(t, []string{added.Keys[0].Kid, next.Kid}, replaced.Keys[0].Kid)

	var jwks identity.JWKS
	server.Client().Get("/oidc/jwks.json").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &jwks)
	require.Len(t, jwks.Keys, 1)
	assert.Equal(t, replaced.Keys[0].Kid, jwks.Keys[0].ID)
}

// A verifier has no login, and reads the documents of a headless server under
// its base path.
func TestIdentityDocuments(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		withIdentity(cfg)
		cfg.Server.BasePath = "/ops"
		cfg.Server.Headless = true
		cfg.Server.Auth.Mode = config.AuthModeBasic
		cfg.Server.Auth.Basic.Username = "admin"
		cfg.Server.Auth.Basic.Password = "secret"
	}))
	client := server.Client()

	var discovery map[string]any
	client.Get("/ops/oidc/.well-known/openid-configuration").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &discovery)
	assert.Equal(t, "https://dagu.example.com/ops/oidc", discovery["issuer"])
	assert.Equal(t, "https://dagu.example.com/ops/oidc/jwks.json", discovery["jwks_uri"])

	assertNotFoundUncached(t, client, "/ops/oidc/jwks.json")
	createIdentityKeys(t, server)
	require.Eventually(t, func() bool {
		return client.Get("/ops/oidc/jwks.json").Send(t).Response.StatusCode() == http.StatusOK
	}, 10*time.Second, 200*time.Millisecond)
	served := client.Get("/ops/oidc/jwks.json").ExpectStatus(http.StatusOK).Send(t)
	assert.Equal(t, "application/json", served.Response.Header().Get("Content-Type"))
	var jwks struct{ Keys []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(served.Body), &jwks))
	require.Len(t, jwks.Keys, 1)
	for member := range jwks.Keys[0] {
		assert.Contains(t, []string{"kty", "use", "alg", "kid", "n", "e"}, member)
	}
}

// assertNotFoundUncached checks that no cache keeps the answer that a document
// does not exist. A proxy that kept it would hide the first key.
func assertNotFoundUncached(t *testing.T, client *test.APIClient, path string) {
	t.Helper()
	missing := client.Get(path).ExpectStatus(http.StatusNotFound).Send(t)
	assert.Equal(t, "no-store", missing.Response.Header().Get("Cache-Control"), path)
}

func TestIdentityOff(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Identity.PublicURL = "https://dagu.example.com"
	}))
	client := server.Client()
	assertNotFoundUncached(t, client, "/oidc/.well-known/openid-configuration")
	assertNotFoundUncached(t, client, "/oidc/jwks.json")
	client.Get("/api/v1/identity").ExpectStatus(http.StatusNotFound).Send(t)
	client.Post("/api/v1/identity/rotate", map[string]bool{}).ExpectStatus(http.StatusNotFound).Send(t)
	client.Post("/api/v1/identity/setup", map[string]string{"connection": "target"}).ExpectStatus(http.StatusNotFound).Send(t)
}
