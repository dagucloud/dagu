// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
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
	a.refreshModels(created)
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateConnection201JSONResponse(resp), nil
}

// errSharedKeyConnection refuses a connection request that names a shared
// key: only the key's Share attaches it to a namespace.
var errSharedKeyConnection = badConnectionRequest("A connection request names no shared key: an admin attaches a shared key to a namespace with its Share, POST /oauth-apps/{appId}/shares")

// createModelConnection creates the model connection that body describes in
// ws, connected with its key, or with no key for the none grant. A
// credential write that fails removes the record again, so no connection
// is left without the key it was created with.
func (a *API) createModelConnection(ctx context.Context, ws string, body *api.CreateConnectionRequest) (*connection.Connection, error) {
	if valueOf(body.Provider) != api.CreateConnectionRequestProviderModel {
		return nil, badConnectionRequest("provider is given only as model; other connections take the provider of their app")
	}
	if body.App != nil {
		return nil, errSharedKeyConnection
	}
	if body.Resource != nil || body.Client != nil {
		return nil, badConnectionRequest("A model connection takes no resource or client")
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
	modelsURL, err := customModelsURL(valueOf(body.Preset), body.ModelsUrl)
	if err != nil {
		return nil, err
	}
	var customModels *connection.CustomModels
	if modelsURL != nil {
		customModels = modelsURL.Shown()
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
			CustomModels:  customModels,
		},
	}
	created, err := a.storeInWorkspace(ctx, ws, conn)
	if err != nil {
		return nil, err
	}
	change, err := a.connectEngine.UpdateModel(ctx, created, connect.ModelUpdate{Key: key, Endpoints: endpoints, ModelsURL: modelsURL})
	if err != nil {
		if removeErr := a.connectEngine.Remove(context.WithoutCancel(ctx), created); removeErr != nil {
			logger.Warn(ctx, "Failed to remove a model connection whose key was not saved", tag.Name(created.Name), tag.Error(removeErr))
		}
		return nil, connectionWriteError("save the connection's key", err)
	}
	return change.Updated, nil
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
// protocols, its models URL, or its allowed models. The audit entry records
// the origins that the key went to before a change of them, and never the
// key.
func (a *API) updateModelConnection(ctx context.Context, conn *connection.Connection, body *api.UpdateConnectionRequest) (api.Connection, error) {
	if body.Services != nil || body.Scopes != nil || body.BoundHosts != nil || body.AllowTokenExport != nil {
		return api.Connection{}, badConnectionRequest("A model connection has no services, scopes, bound hosts, or token export")
	}
	u := connect.ModelUpdate{Key: strings.TrimSpace(valueOf(body.Key)), AllowedModels: body.AllowedModels}
	if body.ModelsUrl != nil && conn.Model != nil {
		modelsURL, err := customModelsURL(conn.Model.Preset, body.ModelsUrl)
		if err != nil {
			return api.Connection{}, err
		}
		u.ModelsURL = modelsURL
	}
	if body.Protocols != nil && conn.Model != nil {
		endpoints, err := connection.PresetEndpoints(conn.Model.Preset, modelEndpoints(body.Protocols))
		if err != nil {
			return api.Connection{}, badConnectionRequest(err.Error())
		}
		u.Endpoints = endpoints
	}
	change, err := a.connectEngine.UpdateModel(ctx, conn, u)
	if errors.Is(err, connection.ErrNotFound) {
		return api.Connection{}, errConnectionNotFound
	}
	if err != nil {
		return api.Connection{}, connectionWriteError("update connection", err)
	}
	updated := change.Updated
	details := connectionAuditDetails(updated)
	details["key_set"] = u.Key != ""
	if before := modelOrigins(change.Previous); change.ModelsURLChanged || !maps.Equal(before, modelOrigins(updated)) {
		details["previous_origins"] = before
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_update", details)
	if change.Written {
		a.refreshModels(updated)
	}
	return a.connectionResponse(ctx, updated)
}

// refreshModels starts a read of conn's models in the background after a
// change wrote a new credential.
func (a *API) refreshModels(conn *connection.Connection) {
	if a.modelCatalog != nil {
		a.modelCatalog.Refresh(conn)
	}
}

// hasModelFields reports whether a create request sets a field that only a
// model connection takes.
func hasModelFields(body *api.CreateConnectionRequest) bool {
	return body.Preset != nil || body.Protocols != nil || body.ModelsUrl != nil || body.AllowedModels != nil || body.Key != nil
}

// customModelsURL returns the models URL that m sets on a connection of
// preset, an empty one when m removes it, or nil when m is nil. It fails as
// connection.ValidateModelsURL does.
func customModelsURL(preset string, m *api.ModelsUrlRequest) (*connection.CustomModelsURL, error) {
	if m == nil {
		return nil, nil
	}
	out := connection.CustomModelsURL{URL: strings.TrimSpace(m.Url)}
	if out.URL != "" && m.Protocol != nil {
		out.Protocol = connection.Protocol(*m.Protocol)
	}
	if err := connection.ValidateModelsURL(preset, out); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	return &out, nil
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

// modelsURLAuditKey is the key of the models URL's origin among the
// origins of an audit entry, beside the protocols' keys.
const modelsURLAuditKey = "models_url"

// modelOrigins returns the origin of each protocol of conn and of its models
// URL, which is all that responses and audit entries show of its URLs.
func modelOrigins(conn *connection.Connection) map[string]string {
	if conn.Model == nil {
		return nil
	}
	origins := make(map[string]string, len(conn.Model.Protocols)+1)
	for protocol, p := range conn.Model.Protocols {
		origins[string(protocol)] = p.Origin
	}
	if m := conn.Model.CustomModels; m != nil {
		origins[modelsURLAuditKey] = m.Origin
	}
	return origins
}

// setModelFields sets what resp shows of a model connection: its preset,
// origins, auth forms, models URL's origin and protocol, and allowed
// models, and whether and when its key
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
	if cm := m.CustomModels; cm != nil {
		resp.ModelsUrl = &api.ModelsUrl{Origin: cm.Origin, Protocol: api.ModelProtocolName(cm.Protocol)}
	}
	resp.AllowedModels = new(nonNil(m.AllowedModels))
	var keySet bool
	switch {
	case m.SharedKey != nil:
		// A shared key always holds a key.
		keySet = true
		resp.SharedKey = &m.SharedKey.Name
		resp.KeyUpdatedAt = ptrOf(m.SharedKey.KeyUpdatedAt)
	case state != nil && state.ModelCredential != nil:
		keySet = state.ModelCredential.Key != ""
		resp.KeyUpdatedAt = ptrOf(state.ModelCredential.KeyUpdatedAt)
	}
	resp.KeySet = &keySet
}

// sharedKeyRejected reports whether conn is on a shared key that its
// provider rejected, which every connection on the key shows as its own
// status.
func sharedKeyRejected(conn *connection.Connection) bool {
	shared := sharedKeyOf(conn)
	return shared != nil && shared.Status == connection.AppStatusInvalid
}

// sharedKeyOf returns what conn shows of its shared key, or nil when it has
// none.
func sharedKeyOf(conn *connection.Connection) *connection.SharedKey {
	if conn.Model == nil {
		return nil
	}
	return conn.Model.SharedKey
}

// GetConnectionModels returns the stored model catalog of a model
// connection, starting a read in the background when it is due.
func (a *API) GetConnectionModels(ctx context.Context, request api.GetConnectionModelsRequestObject) (api.GetConnectionModelsResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	if a.modelCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	catalog, err := a.modelCatalog.Catalog(ctx, conn)
	if err != nil {
		return nil, modelCatalogError(err)
	}
	return api.GetConnectionModels200JSONResponse(toModelCatalog(catalog)), nil
}

// ReloadConnectionModels reads the models of a model connection now and
// returns the catalog that the read saved. The read runs to its end, within
// its budget, also when the client leaves, so each reload is audited once
// with its outcome before the answer.
func (a *API) ReloadConnectionModels(ctx context.Context, request api.ReloadConnectionModelsRequestObject) (api.ReloadConnectionModelsResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	if a.modelCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	catalog, err := a.reloadModels(ctx, conn)
	if refused(err) {
		return nil, modelCatalogError(err)
	}
	details := connectionAuditKey(conn)
	details["ok"] = err == nil && catalog.Error == ""
	a.logAudit(context.WithoutCancel(ctx), audit.CategoryConnection, "connection_models_reload", details)
	if err != nil {
		return nil, modelCatalogError(err)
	}
	return api.ReloadConnectionModels200JSONResponse(toModelCatalog(catalog)), nil
}

// reloadModels reads the models of conn now, as Reload and Test of a model
// connection do, and waits for the read even when the client leaves.
func (a *API) reloadModels(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if a.modelCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	return a.modelCatalog.Reload(context.WithoutCancel(ctx), conn)
}

// testModelConnection reads the models of conn, a model connection, and
// returns the read's result as the one probe of the connection.
func (a *API) testModelConnection(ctx context.Context, conn *connection.Connection) (api.TestConnectionResponseObject, error) {
	catalog, err := a.reloadModels(ctx, conn)
	if err != nil {
		return nil, modelCatalogError(err)
	}
	return api.TestConnection200JSONResponse{Services: toConnectionProbes([]connection.Probe{{Error: catalog.Error}})}, nil
}

// modelCatalogError maps an error of the model catalog to the API's.
func modelCatalogError(err error) error {
	var apiErr *Error
	switch {
	case errors.As(err, &apiErr):
		return err
	case refused(err):
		return badConnectionRequest(err.Error())
	}
	return fmt.Errorf("failed to read the model catalog: %w", err)
}

// refused reports whether err refuses a connection that has no catalog,
// before any read starts.
func refused(err error) bool {
	return errors.Is(err, modelcatalog.ErrNoModelsURL) || errors.Is(err, connection.ErrNotModelConnection)
}

func toModelCatalog(c *connection.ModelCatalog) api.ModelCatalog {
	resp := api.ModelCatalog{
		Models:      make([]api.CatalogModel, len(c.Models)),
		Truncated:   c.Truncated,
		RefreshedAt: ptrOf(c.RefreshedAt),
		Error:       ptrOf(c.Error),
		ErrorAt:     ptrOf(c.ErrorAt),
	}
	for i, m := range c.Models {
		efforts := make([]api.CatalogModelEfforts, len(m.Efforts))
		for j, level := range m.Efforts {
			efforts[j] = api.CatalogModelEfforts(level)
		}
		resp.Models[i] = api.CatalogModel{Id: m.ID, DisplayName: ptrOf(m.DisplayName), Efforts: efforts}
	}
	return resp
}
