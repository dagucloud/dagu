// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"slices"
	"testing"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/require"
)

// The document lists the connection endpoints, their tag, and the
// components only they use only while connections are on. Components that
// other endpoints use stay, whatever their names.
func TestOpenapiJSON_Connections(t *testing.T) {
	t.Parallel()

	for _, connectionsOn := range []bool{false, true} {
		a := &API{config: &config.Config{ConnectionsEnabled: connectionsOn}}
		resp, err := a.GetOpenapiJson(t.Context(), openapiv1.GetOpenapiJsonRequestObject{})
		require.NoError(t, err)
		body, err := json.Marshal(resp)
		require.NoError(t, err)

		var doc struct {
			Paths map[string]json.RawMessage `json:"paths"`
		}
		require.NoError(t, json.Unmarshal(body, &doc))
		for _, path := range []string{"/oauth-apps", "/connections", "/connections/{name}", "/connection-attention", "/connection-providers", "/connections/{name}/token", "/model-choices"} {
			_, listed := doc.Paths[path]
			require.Equal(t, connectionsOn, listed, path)
		}
		require.Contains(t, doc.Paths, "/node-connection-tests")

		var parts struct {
			Tags []struct {
				Name string `json:"name"`
			} `json:"tags"`
			Components struct {
				Schemas    map[string]json.RawMessage `json:"schemas"`
				Parameters map[string]json.RawMessage `json:"parameters"`
			} `json:"components"`
		}
		require.NoError(t, json.Unmarshal(body, &parts))
		tagged := slices.ContainsFunc(parts.Tags, func(tag struct {
			Name string `json:"name"`
		}) bool {
			return tag.Name == "connections"
		})
		require.Equal(t, connectionsOn, tagged, "connections tag")
		for _, schema := range []string{"Connection", "OAuthApp", "ConnectionAttention", "ConnectionProvider", "OAuthAppEndpoints", "OAuthTokenAuth"} {
			_, listed := parts.Components.Schemas[schema]
			require.Equal(t, connectionsOn, listed, schema)
		}
		_, listed := parts.Components.Parameters["ConnectionName"]
		require.Equal(t, connectionsOn, listed, "ConnectionName parameter")
		for _, schema := range []string{"NodeConnection", "WorkerConnection"} {
			require.Contains(t, parts.Components.Schemas, schema)
		}
	}
}
