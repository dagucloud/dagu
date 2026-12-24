// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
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

// withIdentity turns workload identity on, on a server that is connected to Dagu
// Cloud.
func withIdentity(t *testing.T) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.WorkloadIdentityEnabled = true
		test.ConnectToCloud(t, cfg)
	}
}

// cloudIssuer is the issuer of the server called serverID that withIdentity
// connected.
func cloudIssuer(serverID string) string {
	return test.CloudURL + "/oidc/servers/" + serverID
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
	server := setupBuiltinAuthServer(t, withIdentity(t))
	admin := getAdminToken(t, server)
	rotate := func(step string, status int) *test.Response {
		return server.Client().Post("/api/v1/identity/rotate", map[string]string{"step": step}).
			WithBearerToken(admin).ExpectStatus(status).Send(t)
	}

	developer := createAPIKeyForRole(t, server, admin, "developer", api.UserRoleDeveloper)
	server.Client().Get("/api/v1/identity").ExpectStatus(http.StatusUnauthorized).Send(t)
	server.Client().Get("/api/v1/identity").WithBearerToken(developer).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/identity/rotate", map[string]string{"step": "add"}).WithBearerToken(developer).
		ExpectStatus(http.StatusForbidden).Send(t)

	rotate("add", http.StatusConflict)
	createIdentityKeys(t, server)
	var before api.IdentityStatus
	server.Client().Get("/api/v1/identity").WithBearerToken(admin).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &before)
	assert.NotEmpty(t, before.ServerId)
	assert.Equal(t, new(cloudIssuer(before.ServerId)), before.Issuer)
	assert.Nil(t, before.Error)
	assert.Nil(t, before.CloudUpload)
	assert.Contains(t, before.TrustBoundary, "DAG authors can mint a token with any sub")
	assert.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent}, identityKeyStates(before))

	var added api.IdentityStatus
	rotate("add", http.StatusOK).Unmarshal(t, &added)
	require.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent, api.IdentityKeyStateNext}, identityKeyStates(added))
	next := added.Keys[1]

	rotate("later", http.StatusBadRequest)
	refused := rotate("activate", http.StatusConflict)
	assert.Contains(t, refused.Body, next.CreatedAt.Add(time.Hour).UTC().Format(time.RFC3339))

	var replaced api.IdentityStatus
	rotate("replace", http.StatusOK).Unmarshal(t, &replaced)
	require.Equal(t, []api.IdentityKeyState{api.IdentityKeyStateCurrent}, identityKeyStates(replaced))
	assert.NotContains(t, []string{added.Keys[0].Kid, next.Kid}, replaced.Keys[0].Kid)
}

// The status of a server that is not connected to Dagu Cloud says how to
// connect it, beside the issuer that it will have.
func TestIdentityNotConnected(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.WorkloadIdentityEnabled = true
		cfg.Identity.CloudURL = test.CloudURL
	}))
	var status api.IdentityStatus
	server.Client().Get("/api/v1/identity").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &status)
	assert.Equal(t, new(cloudIssuer(status.ServerId)), status.Issuer)
	assert.Equal(t, new(identity.ErrNotConnected.Error()), status.Error)
	assert.Empty(t, status.Keys)
}

// fakeCloudIssuer is Dagu Cloud as the issuer of one server.
type fakeCloudIssuer struct {
	issuer string
	down   atomic.Bool
	served chan identity.JWKS
}

func (*fakeCloudIssuer) LicenseID() string { return "lic-1" }

func (c *fakeCloudIssuer) PublishIdentityKeys(_ context.Context, keys identity.JWKS, _ string) (cloudconn.IdentityIssuer, error) {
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

// newCloudHostedServer returns a server whose first key Dagu Cloud has already.
// The API rotates the keys in the store that rotated returns.
func newCloudHostedServer(t *testing.T, rotated func(identity.KeyStore) identity.KeyStore) (test.Server, *fakeCloudIssuer) {
	t.Helper()
	cfg := &config.Config{
		Paths:    config.PathsConfig{DataDir: t.TempDir()},
		Identity: config.IdentityConfig{CloudURL: "https://console.example.com"},
	}
	test.ConnectToCloud(t, cfg)
	stores := file.NewServerStores(cfg)
	identityServer, err := stores.IdentityServer()
	require.NoError(t, err)
	issuer, err := identityServer.IssuerURL()
	require.NoError(t, err)
	_, err = identity.EnsureKeys(t.Context(), stores.IdentityKeyStore(), time.Now())
	require.NoError(t, err)
	cloud := &fakeCloudIssuer{issuer: issuer, served: make(chan identity.JWKS, 4)}
	uploader := cloudidentity.New(cloudidentity.Config{
		Server: identityServer, Keys: stores.IdentityKeyStore(), Cloud: cloud,
		State: monitor.NewStateStore(filepath.Join(cfg.Paths.DataDir, "state.json")),
	})
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(c *config.Config) {
			c.WorkloadIdentityEnabled = true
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
	server.Client().Post("/api/v1/identity/rotate", map[string]string{"step": "add"}).
		WithBearerToken(getAdminToken(t, server)).ExpectStatus(http.StatusInternalServerError).Send(t)
	select {
	case served := <-cloud.served:
		assert.Len(t, served.Keys, 2)
	case <-time.After(30 * time.Second):
		t.Fatal("Dagu Cloud did not get the keys that the rotation stored")
	}
}

// A rotation reaches Dagu Cloud, and GET /identity tells whether it has the
// keys. A next key that it lacks cannot be activated.
func TestIdentityRotateReachesDaguCloud(t *testing.T) {
	t.Parallel()
	server, cloud := newCloudHostedServer(t, func(store identity.KeyStore) identity.KeyStore { return store })

	admin := getAdminToken(t, server)
	rotate := func(step string, status int) *test.Response {
		return server.Client().Post("/api/v1/identity/rotate", map[string]string{"step": step}).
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
	rotate("add", http.StatusOK)
	status := waitForUpload(func(upload api.IdentityCloudUpload) bool { return upload.Error != nil })
	assert.Equal(t, "cloud is down", *status.CloudUpload.Error)
	assert.Nil(t, status.CloudUpload.AcknowledgedAt)
	assert.Nil(t, status.Keys[1].ActivatableAt)
	assert.Contains(t, rotate("activate", http.StatusConflict).Body, "Dagu Cloud does not have the next key")

	cloud.down.Store(false)
	served := (<-cloud.served).Keys
	require.Len(t, served, 2)
	status = waitForUpload(func(upload api.IdentityCloudUpload) bool { return upload.AcknowledgedAt != nil })
	assert.Nil(t, status.CloudUpload.Error)
	assert.Equal(t, served[1].ID, status.Keys[1].Kid)
	assert.Equal(t, new(status.CloudUpload.AcknowledgedAt.Add(time.Hour)), status.Keys[1].ActivatableAt)
	assert.Contains(t, rotate("activate", http.StatusConflict).Body, "it can be activated from")
}

func TestIdentityOff(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	client := server.Client()
	client.Get("/api/v1/identity").ExpectStatus(http.StatusNotFound).Send(t)
	client.Post("/api/v1/identity/rotate", map[string]string{"step": "add"}).ExpectStatus(http.StatusNotFound).Send(t)
	for _, path := range []string{"/api/v1/identity/setup", "/api/v1/identity/test"} {
		client.Post(path, map[string]string{"identity": "target"}).ExpectStatus(http.StatusNotFound).Send(t)
	}
}
