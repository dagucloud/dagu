// Copyright (C) 2026 Yota Hamada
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
)

// While projects are on, the connections API addresses the connections of
// the project a request names. A connection created in a project is listed
// there alone, under the workspace global, and is kept in the project's
// settings. A request that names a workspace is refused.
func TestConnectionsInProjects(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	resp := server.Client().Post("/api/v1/oauth-apps", googleAppRequest()).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var app api.OAuthApp
	resp.Unmarshal(t, &app)
	body := api.CreateConnectionRequest{
		Name: "work", App: &app.Id,
		Services: []api.ConnectionServiceRequest{{Name: "gmail", Access: api.ConnectionAccessRead}},
	}

	server.Client().Post("/api/v1/connections?project=weather&workspace=ops", body).
		WithBearerToken(token).ExpectStatus(http.StatusBadRequest).Send(t)
	resp = server.Client().Post("/api/v1/connections?project=weather", body).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var created api.Connection
	resp.Unmarshal(t, &created)
	assert.Equal(t, "global", created.Workspace)
	assert.FileExists(t, filepath.Join(server.Config.Paths.DataDir, "projects", "weather", "settings", "connections", "work.json"))

	list := func(project string) []string {
		t.Helper()
		resp := server.Client().Get("/api/v1/connections?project=" + project).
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
	server.Client().Get("/api/v1/connections/work?project=default").
		WithBearerToken(token).ExpectStatus(http.StatusNotFound).Send(t)
}

// While projects are on, a manager of some project reads the OAuth apps
// its connections use, and a viewer does not.
func TestOAuthAppsReadByProjectManager(t *testing.T) {
	t.Parallel()
	server := setupProjectsAuthServerWith(t, func(cfg *config.Config) { cfg.ConnectionsEnabled = true }, "weather")
	token := getAdminToken(t, server)
	manager := createAPIKey(t, server, token, newProjectAPIKeyRequest("weather-manager",
		api.ProjectGrant{Project: "weather", Role: api.UserRoleManager}))
	viewer := createAPIKey(t, server, token, newProjectAPIKeyRequest("weather-viewer",
		api.ProjectGrant{Project: "weather", Role: api.UserRoleViewer}))

	server.Client().Get("/api/v1/oauth-apps").
		WithBearerToken(manager.Key).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Get("/api/v1/oauth-apps").
		WithBearerToken(viewer.Key).ExpectStatus(http.StatusForbidden).Send(t)
}
