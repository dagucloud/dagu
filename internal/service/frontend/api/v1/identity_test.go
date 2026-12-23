// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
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
	assert.Nil(t, before.CloudUpload)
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

// fakeCloudIssuer is Dagu Cloud as the issuer of one server.
type fakeCloudIssuer struct {
	issuer string
	down   atomic.Bool
	served chan identity.JWKS
}

func (*fakeCloudIssuer) LicenseID() string { return "lic-1" }

func (c *fakeCloudIssuer) PublishIdentityKeys(_ context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	if c.down.Load() {
		return cloudconn.IdentityIssuer{}, errors.New("cloud is down")
	}
	c.served <- keys
	return cloudconn.IdentityIssuer{Issuer: c.issuer, JWKS: keys}, nil
}

// lateFailure is a key store whose updates fail after they stored the keys, as
// when the sync of the directory fails.
type lateFailure struct{ identity.KeyStore }

func (s lateFailure) UpdateKeys(ctx context.Context, fn func(identity.KeySet) (identity.KeySet, error)) (identity.KeySet, error) {
	if _, err := s.KeyStore.UpdateKeys(ctx, fn); err != nil {
		return nil, err
	}
	return nil, errors.New("sync the directory: input/output error")
}

// newCloudHostedServer returns a server that is pinned to its issuer at Dagu
// Cloud, which has its first key already. The API rotates the keys in the store
// that rotated returns.
func newCloudHostedServer(t *testing.T, rotated func(identity.KeyStore) identity.KeyStore) (test.Server, *fakeCloudIssuer) {
	t.Helper()
	cfg := &config.Config{
		Paths:    config.PathsConfig{DataDir: t.TempDir()},
		Identity: config.IdentityConfig{CloudURL: "https://console.example.com"},
	}
	stores := file.NewServerStores(cfg)
	identityServer, err := stores.IdentityServer()
	require.NoError(t, err)
	issuer, err := identityServer.IssuerURL(identity.IssuerCloud)
	require.NoError(t, err)
	_, err = stores.IdentityKeyStore().PinIssuer(t.Context(), issuer)
	require.NoError(t, err)

	identityServer.Licensed = func(context.Context) (bool, error) { return true, nil }
	cloud := &fakeCloudIssuer{issuer: issuer, served: make(chan identity.JWKS, 4)}
	uploader := cloudidentity.New(cloudidentity.Config{
		Server: identityServer, Keys: stores.IdentityKeyStore(), Cloud: cloud,
		State: monitor.NewStateStore(filepath.Join(cfg.Paths.DataDir, "state.json")),
	})
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(c *config.Config) {
			withIdentity(c)
			c.Paths.DataDir, c.Identity.CloudURL = cfg.Paths.DataDir, cfg.Identity.CloudURL
		}),
		test.WithServerOptions(
			frontend.WithAPIOption(apiv1.WithCloudIdentity(uploader)),
			frontend.WithAPIOption(apiv1.WithWorkloadIdentity(
				identity.NewPublisher(identity.NewMinter(rotated(stores.IdentityKeyStore()), identityServer)))),
		))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		uploader.Run(t.Context())
	}()
	t.Cleanup(func() { <-stopped })
	require.Len(t, (<-cloud.served).Keys, 1)
	return server, cloud
}

// A rotation that fails can have stored its keys. Dagu Cloud gets them all the
// same, since the rotation may have replaced a key that leaked.
func TestIdentityFailedRotateReachesDaguCloud(t *testing.T) {
	t.Parallel()
	server, cloud := newCloudHostedServer(t, func(store identity.KeyStore) identity.KeyStore { return lateFailure{store} })
	server.Client().Post("/api/v1/identity/rotate", map[string]bool{}).
		WithBearerToken(getAdminToken(t, server)).ExpectStatus(http.StatusInternalServerError).Send(t)
	select {
	case served := <-cloud.served:
		assert.Len(t, served.Keys, 2)
	case <-time.After(30 * time.Second):
		t.Fatal("Dagu Cloud did not get the keys that the rotation stored")
	}
}

// While Dagu Cloud is the issuer, a rotation reaches it, and GET /identity
// tells whether it has the keys. A next key that it lacks cannot be activated.
func TestIdentityRotateReachesDaguCloud(t *testing.T) {
	t.Parallel()
	server, cloud := newCloudHostedServer(t, func(store identity.KeyStore) identity.KeyStore { return store })

	admin := getAdminToken(t, server)
	rotate := func(activate bool, status int) *test.Response {
		return server.Client().Post("/api/v1/identity/rotate", map[string]bool{"activate": activate}).
			WithBearerToken(admin).ExpectStatus(status).Send(t)
	}
	waitForUpload := func(done func(api.IdentityCloudUpload) bool) api.IdentityStatus {
		var status api.IdentityStatus
		require.Eventually(t, func() bool {
			status = api.IdentityStatus{}
			server.Client().Get("/api/v1/identity").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &status)
			return status.CloudUpload != nil && done(*status.CloudUpload)
		}, 30*time.Second, 50*time.Millisecond)
		return status
	}

	cloud.down.Store(true)
	rotate(false, http.StatusOK)
	status := waitForUpload(func(upload api.IdentityCloudUpload) bool { return upload.Error != nil })
	assert.Equal(t, "cloud is down", *status.CloudUpload.Error)
	assert.Nil(t, status.CloudUpload.AcknowledgedAt)
	assert.Nil(t, status.Keys[1].ActivatableAt)
	assert.Contains(t, rotate(true, http.StatusConflict).Body, "Dagu Cloud does not have the next key")

	cloud.down.Store(false)
	served := (<-cloud.served).Keys
	require.Len(t, served, 2)
	status = waitForUpload(func(upload api.IdentityCloudUpload) bool { return upload.AcknowledgedAt != nil })
	assert.Nil(t, status.CloudUpload.Error)
	assert.Equal(t, new(api.IdentityIssuerSourceCloud), status.IssuerSource)
	assert.Equal(t, served[1].ID, status.Keys[1].Kid)
	assert.Equal(t, new(status.CloudUpload.AcknowledgedAt.Add(time.Hour)), status.Keys[1].ActivatableAt)
	assert.Contains(t, rotate(true, http.StatusConflict).Body, "it can be activated from")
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
