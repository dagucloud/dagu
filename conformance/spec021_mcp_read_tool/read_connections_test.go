// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec021_mcp_read_tool_test

import (
	"encoding/json"
	"testing"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/require"
)

const connectionClientSecret = "conformance-client-secret"

// A viewer reads the global connections and one connection, without its
// tools, which need a developer, and without the app's client secret.
func TestReadConnectionTargets(t *testing.T) {
	server := mcptest.NewAuthServer(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true })
	server.CreateConnection(t, "work", connectionClientSecret)
	session := server.Connect(t, server.CreateAPIKey(t, "viewer", api.CreateAPIKeyRequestAllowedSurfacesMcp))

	t.Run("connections lists the workspace's connections", func(t *testing.T) {
		data := requireData(t, requireReadSuccess(t, callRead(t, session, map[string]any{"target": "connections"}), "connections", "", "", ""))
		item := requireItem(t, requireItems(t, data), "name", "work")
		require.Equal(t, "google", item["provider"])
		require.Equal(t, "pending", item["status"])
		require.NotContains(t, item, "tools")
		requireNoSecret(t, data)
	})

	t.Run("connection omits tools for a viewer", func(t *testing.T) {
		data := requireData(t, requireReadSuccess(t, callRead(t, session, map[string]any{"target": "connection", "name": "work"}), "connection", "", "", ""))
		require.Equal(t, "work", data["name"])
		require.NotContains(t, data, "tools")
		require.NotEmpty(t, requireString(t, data, "toolsOmitted"))
		requireNoSecret(t, data)
	})

	t.Run("an unknown connection is not found", func(t *testing.T) {
		requireReadError(t, callRead(t, session, map[string]any{"target": "connection", "name": "missing"}), "resource_not_found")
	})
}

func requireNoSecret(t *testing.T, data map[string]any) {
	t.Helper()

	payload, err := json.Marshal(data)
	require.NoError(t, err)
	require.NotContains(t, string(payload), connectionClientSecret)
}

// While experimental_connections is off, both targets read as unknown.
func TestReadConnectionTargetsOff(t *testing.T) {
	server := mcptest.NewAuthServer(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = false })
	session := server.Connect(t, server.CreateAPIKey(t, "viewer", api.CreateAPIKeyRequestAllowedSurfacesMcp))

	for _, args := range []map[string]any{
		{"target": "connections"},
		{"target": "connection", "name": "work"},
	} {
		requireReadError(t, callRead(t, session, args), "unsupported_read_target")
	}
}
