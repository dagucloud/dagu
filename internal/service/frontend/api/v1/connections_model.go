// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"maps"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

// createModel creates the model connection that body describes in ws.
func (a *API) createModel(ctx context.Context, ws string, body *api.CreateConnectionRequest) (api.CreateConnectionResponseObject, error) {
	created, err := a.createModelConnection(ctx, ws, body)
	if err != nil {
		return nil, err
	}
	details := connectionAuditDetails(created)
	details["key_set"] = created.Grant == connection.GrantAPIKey
	a.logAudit(ctx, audit.CategoryConnection, "connection_create", details)
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateConnection201JSONResponse(resp), nil
}

// createModelConnection creates the model connection that body describes in
// ws, connected with its key, or with no key for the none grant. A
// credential write that fails removes the record again, so no connection
// is left without the key it was created with.
func (a *API) createModelConnection(ctx context.Context, ws string, body *api.CreateConnectionRequest) (*connection.Connection, error) {
	if valueOf(body.Provider) != api.CreateConnectionRequestProviderModel {
		return nil, badConnectionRequest("provider is given only as model; other connections take the provider of their app")
	}
	if body.App != nil || body.Resource != nil || body.Client != nil {
		return nil, badConnectionRequest("A model connection holds its own key and takes no app, resource, or client")
	}
	grant := connection.GrantAPIKey
	if body.Grant != nil {
		grant = connection.Grant(*body.Grant)
	}
	key := strings.TrimSpace(valueOf(body.Key))
	switch {
	case grant == connection.GrantAPIKey && key == "":
		return nil, badConnectionRequest("A model connection of the api_key grant needs key")
	case grant == connection.GrantNone && key != "":
		return nil, badConnectionRequest("A model connection of the none grant holds no key")
	case key != "":
		if err := connection.ValidateKey(key); err != nil {
			return nil, badConnectionRequest(err.Error())
		}
	}
	endpoints, err := connection.PresetEndpoints(valueOf(body.Preset), modelEndpoints(body.Protocols))
	if err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	conn := &connection.Connection{
		Workspace: ws,
		Name:      body.Name,
		Provider:  connection.ProviderModel,
		Grant:     grant,
		// The record refuses these fields, naming them.
		Services:         connectionServices(body.Services),
		Scopes:           valueOf(body.Scopes),
		BoundHosts:       valueOf(body.BoundHosts),
		AllowTokenExport: valueOf(body.AllowTokenExport),
		Model: &connection.ModelSettings{
			Preset:        valueOf(body.Preset),
			Protocols:     connection.ModelProtocols(endpoints),
			AllowedModels: valueOf(body.AllowedModels),
		},
	}
	created, err := a.storeInWorkspace(ctx, ws, conn)
	if err != nil {
		return nil, err
	}
	updated, _, err := a.connectEngine.UpdateModel(ctx, created, connect.ModelUpdate{Key: key, Endpoints: endpoints})
	if err != nil {
		if removeErr := a.connectEngine.Remove(context.WithoutCancel(ctx), created); removeErr != nil {
			logger.Warn(ctx, "Failed to remove a model connection whose key was not saved", tag.Name(created.Name), tag.Error(removeErr))
		}
		return nil, connectionWriteError("save the connection's key", err)
	}
	return updated, nil
}

// storeInWorkspace stores conn, a new connection of ws. Workspace deletes
// and renames hold the write lock while they check for connections, so
// none runs between the workspace check and the create.
func (a *API) storeInWorkspace(ctx context.Context, ws string, conn *connection.Connection) (*connection.Connection, error) {
	a.workspaceWikiMu.RLock()
	defer a.workspaceWikiMu.RUnlock()
	if err := a.requireWorkspaceExists(ctx, ws); err != nil {
		return nil, err
	}
	return a.storeConnection(ctx, conn)
}

// updateModelConnection changes conn, a model connection: its key, its
// protocols, or its allowed models. The audit entry records the origins
// that the key went to before a change of them, and never the key.
func (a *API) updateModelConnection(ctx context.Context, conn *connection.Connection, body *api.UpdateConnectionRequest) (api.Connection, error) {
	if body.Services != nil || body.Scopes != nil || body.BoundHosts != nil || body.AllowTokenExport != nil {
		return api.Connection{}, badConnectionRequest("A model connection has no services, scopes, bound hosts, or token export")
	}
	u := connect.ModelUpdate{Key: strings.TrimSpace(valueOf(body.Key)), AllowedModels: body.AllowedModels}
	if body.Protocols != nil && conn.Model != nil {
		endpoints, err := connection.PresetEndpoints(conn.Model.Preset, modelEndpoints(body.Protocols))
		if err != nil {
			return api.Connection{}, badConnectionRequest(err.Error())
		}
		u.Endpoints = endpoints
	}
	updated, previous, err := a.connectEngine.UpdateModel(ctx, conn, u)
	if errors.Is(err, connection.ErrNotFound) {
		return api.Connection{}, errConnectionNotFound
	}
	if err != nil {
		return api.Connection{}, connectionWriteError("update connection", err)
	}
	details := connectionAuditDetails(updated)
	details["key_set"] = u.Key != ""
	if before := modelOrigins(previous); !maps.Equal(before, modelOrigins(updated)) {
		details["previous_origins"] = before
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_update", details)
	return a.connectionResponse(ctx, updated)
}

// hasModelFields reports whether a create request sets a field that only a
// model connection takes.
func hasModelFields(body *api.CreateConnectionRequest) bool {
	return body.Preset != nil || body.Protocols != nil || body.AllowedModels != nil || body.Key != nil
}

func modelEndpoints(protocols *map[string]api.ModelProtocolRequest) map[connection.Protocol]connection.ModelEndpoint {
	if protocols == nil {
		return nil
	}
	endpoints := make(map[connection.Protocol]connection.ModelEndpoint, len(*protocols))
	for name, p := range *protocols {
		endpoints[connection.Protocol(name)] = connection.ModelEndpoint{
			BaseURL: strings.TrimSpace(valueOf(p.BaseUrl)),
			Auth:    connection.Auth(valueOf(p.Auth)),
		}
	}
	return endpoints
}

// modelOrigins returns the origin of each protocol of conn, which is all
// that responses and audit entries show of its base URLs.
func modelOrigins(conn *connection.Connection) map[string]string {
	if conn.Model == nil {
		return nil
	}
	origins := make(map[string]string, len(conn.Model.Protocols))
	for protocol, p := range conn.Model.Protocols {
		origins[string(protocol)] = p.Origin
	}
	return origins
}

// setModelFields sets what resp shows of a model connection: its preset,
// origins, auth forms, and allowed models, and whether and when its key
// was set, read from state when it is not nil.
func setModelFields(resp *api.Connection, conn *connection.Connection, state *connection.TokenState) {
	m := conn.Model
	if m == nil {
		return
	}
	protocols := make(map[string]api.ModelProtocol, len(m.Protocols))
	for protocol, p := range m.Protocols {
		protocols[string(protocol)] = api.ModelProtocol{Origin: p.Origin, Auth: api.ModelAuth(p.Auth)}
	}
	resp.Preset = &m.Preset
	resp.Protocols = &protocols
	resp.AllowedModels = new(nonNil(m.AllowedModels))
	var keySet bool
	if state != nil && state.ModelCredential != nil {
		keySet = state.ModelCredential.Key != ""
		resp.KeyUpdatedAt = ptrOf(state.ModelCredential.KeyUpdatedAt)
	}
	resp.KeySet = &keySet
}
