// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// The connections API addresses the connections of the namespace a request
// names. A connection created in a namespace is listed there alone, names
// the namespace, and is kept in the namespace's settings. A workspace that a
// request names is not read.
func TestConnectionsInNamespaces(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	body := gmailConnectionRequest(t, server, token, "work")

	resp := server.Client().Post("/api/v1/connections?namespace=weather&workspace=ops", body).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var created api.Connection
	resp.Unmarshal(t, &created)
	assert.Equal(t, "weather", created.Namespace)
	assert.FileExists(t, filepath.Join(server.Config.Paths.DataDir, "namespaces", "weather", "settings", "connections", "work.json"))

	list := func(namespace string) []string {
		t.Helper()
		resp := server.Client().Get("/api/v1/connections?namespace=" + namespace).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		var page api.ConnectionListResponse
		resp.Unmarshal(t, &page)
		var names []string
		for _, conn := range page.Connections {
			names = append(names, conn.Name)
		}
		return names
	}
	require.Equal(t, []string{"work"}, list("weather"))
	assert.Empty(t, list("default"))
	server.Client().Get("/api/v1/connections/work?namespace=default").
		WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
	// The navigation badge counts the connections of the page's namespace.
	server.Client().Get("/api/v1/connection-attention?namespace=weather").
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
}

// dagu_read reads the connections of the namespace it names, and refuses a
// workspace.

func TestMCPReadsNamespaceConnections(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	server.Client().Post("/api/v1/connections?namespace=weather", gmailConnectionRequest(t, server, token, "work")).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	session := connectMCP(t, server, token)

	items := func(namespace string) []any {
		t.Helper()
		output := readMCP(t, session, map[string]any{"target": "connections", "namespace": namespace})
		listed, _ := output["data"].(map[string]any)["items"].([]any)
		return listed
	}
	listed := items("weather")
	require.Len(t, listed, 1)
	assert.Equal(t, "work", listed[0].(map[string]any)["name"])
	assert.Empty(t, items("default"))
	read := readMCP(t, session, map[string]any{"target": "connection", "name": "work", "namespace": "weather"})
	assert.Equal(t, "work", read["data"].(map[string]any)["name"])

	output, failed := callMCP(t, session, "dagu_read", map[string]any{"target": "connections", "namespace": "weather", "workspace": "ops"})
	assert.True(t, failed, output)
	assert.Equal(t, "workspace", output["field"])
	assert.Contains(t, output["message"], "name it with namespace")
}

// gmailConnectionRequest creates an OAuth app as the holder of token, and
// returns a request for a connection called name that uses it.
func gmailConnectionRequest(t *testing.T, server test.Server, token, name string) api.CreateConnectionRequest {
	t.Helper()
	resp := server.Client().Post("/api/v1/oauth-apps", googleAppRequest()).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var app api.OAuthApp
	resp.Unmarshal(t, &app)
	return api.CreateConnectionRequest{
		Name: name, App: &app.Id,
		Services: []api.ConnectionServiceRequest{{Name: "gmail", Access: api.ConnectionAccessRead}},
	}
}

// A manager of some namespace reads the OAuth apps its connections use, and
// a viewer does not.
func TestOAuthAppsReadByNamespaceManager(t *testing.T) {
	t.Parallel()
	server := setupNamespacesAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	manager := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("weather-manager",
		api.NamespaceGrant{Namespace: "weather", Role: api.UserRoleManager}))
	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("weather-viewer",
		api.NamespaceGrant{Namespace: "weather", Role: api.UserRoleViewer}))

	server.Client().Get("/api/v1/oauth-apps").
		WithBearerToken(manager.Key).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/oauth-apps").
		WithBearerToken(viewer.Key).ExpectStatus(http.StatusForbidden).Send(t)
}
