// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A manager creates an mcp connection from the MCP server's URL, on an mcp
// app an admin added, and the connection keeps the URL in canonical form.
// An mcp connection has no services or bound hosts, on create or change,
// needs its URL, takes no URL that is not HTTPS, and takes no client kind
// beside an app. An MCP server whose discovery fails answers 502.
func TestCreateMCPConnection(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	manager := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleManager}}})
	resp, err := f.api.CreateOAuthApp(f.admin(), apigen.CreateOAuthAppRequestObject{Body: &apigen.CreateOAuthAppRequest{
		Name: "tracker", Provider: apigen.CreateOAuthAppRequestProviderMcp, ClientId: new("client-id"),
		ClientType: new(apigen.OAuthClientTypeWeb), Endpoints: endpoints("https://auth.example.com"),
	}})
	require.NoError(t, expectResponse[apigen.CreateOAuthApp201JSONResponse](resp, err))
	app := resp.(apigen.CreateOAuthApp201JSONResponse)
	create := func(name string, change func(*apigen.CreateConnectionRequest)) (apigen.Connection, error) {
		body := &apigen.CreateConnectionRequest{
			Name: name, App: &app.Id, Resource: new("https://MCP.example.com:443/mcp"), Services: []apigen.ConnectionServiceRequest{},
		}
		change(body)
		resp, err := f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: body})
		if err := expectResponse[apigen.CreateConnection201JSONResponse](resp, err); err != nil {
			return apigen.Connection{}, err
		}
		return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse)), nil
	}

	conn, err := create("tracker", func(*apigen.CreateConnectionRequest) {})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameMcp, conn.Provider)
	assert.Equal(t, "https://mcp.example.com/mcp", valueOf(conn.Resource))
	assert.Equal(t, apigen.ConnectionStatusPending, conn.Status)
	patched, err := f.api.UpdateConnection(manager, apigen.UpdateConnectionRequestObject{
		Name: "tracker", Params: apigen.UpdateConnectionParams{Workspace: new("ops")},
		Body: &apigen.UpdateConnectionRequest{BoundHosts: &[]string{"api.example.com"}},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.UpdateConnection200JSONResponse](patched, err))

	_, err = create("services", func(b *apigen.CreateConnectionRequest) {
		b.Services = []apigen.ConnectionServiceRequest{{Name: "gmail", Access: apigen.ConnectionAccessRead}}
	})
	requireStatus(t, http.StatusBadRequest, err)
	// Its token is issued for the MCP server alone.
	_, err = create("bound", func(b *apigen.CreateConnectionRequest) { b.BoundHosts = &[]string{"api.example.com"} })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create("client", func(b *apigen.CreateConnectionRequest) { b.Client = new(apigen.CreateConnectionRequestClientDcr) })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create("no-url", func(b *apigen.CreateConnectionRequest) { b.Resource = nil })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create("plain", func(b *apigen.CreateConnectionRequest) { b.Resource = new("http://mcp.example.com/mcp") })
	requireStatus(t, http.StatusBadRequest, err)
	_, err = create("tracker", func(*apigen.CreateConnectionRequest) {})
	requireStatus(t, http.StatusConflict, err)
	// The .invalid domain never resolves (RFC 6761).
	_, err = create("unreachable", func(b *apigen.CreateConnectionRequest) {
		b.App, b.Resource = nil, new("https://mcp.invalid/mcp")
	})
	requireStatus(t, http.StatusBadGateway, err)
}

// A dcr app belongs to the one connection that registered it: no other
// connection may use it, and it is deleted with that connection.
func TestDeleteMCPConnectionDeletesItsClient(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	ctx := context.Background()
	app, err := f.store.CreateApp(ctx, &connection.App{
		Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindDCR, ClientID: "registered",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	_, err = f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "tracker", Provider: connection.ProviderMCP, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Resource: "https://mcp.example.com/mcp",
	})
	require.NoError(t, err)

	resp, err := f.api.CreateConnection(f.admin(), apigen.CreateConnectionRequestObject{
		Params: apigen.CreateConnectionParams{Workspace: new("ops")},
		Body: &apigen.CreateConnectionRequest{
			Name: "other", App: &app.ID, Resource: new("https://mcp.example.com/mcp"), Services: []apigen.ConnectionServiceRequest{},
		},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CreateConnection201JSONResponse](resp, err))

	del, err := f.api.DeleteConnection(f.admin(), apigen.DeleteConnectionRequestObject{Name: "tracker", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](del, err))
	_, err = f.store.GetApp(ctx, app.ID)
	require.ErrorIs(t, err, connection.ErrAppNotFound)
	assert.Contains(t, auditActions(f.audit), "oauth_app_delete")
}
