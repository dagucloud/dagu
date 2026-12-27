// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// The server reads model catalogs with the ai block of its configuration
// (Spec 093 "When Dagu Reads"). With models_refresh_hours 0, a read of a
// missing catalog starts no read of the provider. models_timeout_sec ends a
// Reload of a provider that does not answer, long before the default.
func TestModelCatalogConfiguration(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(provider.Close)
	server := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) {
		c.ConnectionsEnabled = true
		c.AI.ModelsRefresh = 0
		c.AI.ModelsTimeout = time.Second
	}))
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIChat: {BaseURL: provider.URL + "/v1", Auth: connection.AuthBearer},
	}
	conn, err := store.Create(server.Context, &connection.Connection{
		Workspace: namespace.DefaultName, Name: "local", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "vllm", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(server.Context, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: testModelKey, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)

	server.Client().Get("/api/v1/connections/local/models").ExpectStatus(http.StatusOK).Send(t)
	assert.Never(t, func() bool { return calls.Load() > 0 }, 300*time.Millisecond, 10*time.Millisecond)

	started := time.Now()
	var catalog apigen.ModelCatalog
	server.Client().Post("/api/v1/connections/local/models/reload", nil).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &catalog)
	assert.Less(t, time.Since(started), 5*time.Second)
	assert.Equal(t, int32(1), calls.Load())
	require.NotNil(t, catalog.Error)
	assert.Equal(t, "the provider did not answer in time", *catalog.Error)
}
