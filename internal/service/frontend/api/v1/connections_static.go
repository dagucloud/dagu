// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

// createStatic creates the static mcp connection that body describes in
// ws, with its credential, and lists its tools.
func (a *API) createStatic(ctx context.Context, ws string, body *api.CreateConnectionRequest) (api.CreateConnectionResponseObject, error) {
	created, err := a.createStaticConnection(ctx, ws, body)
	if created != nil {
		a.logAudit(ctx, audit.CategoryConnection, "connection_create", a.staticAuditDetails(ctx, created))
	}
	if err != nil {
		return nil, err
	}
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateConnection201JSONResponse(resp), nil
}

// createStaticConnection stores the record of the static mcp connection
// that body describes in ws, then its credential, which lists its tools. A
// credential write that fails removes the record again, so no connection
// is left without the values it was created with. When only the status
// write after the listing fails, the connection stays, and it is returned
// with the error.
func (a *API) createStaticConnection(ctx context.Context, ws string, body *api.CreateConnectionRequest) (*connection.Connection, error) {
	switch {
	case body.Provider != nil && *body.Provider != api.CreateConnectionRequestProviderMcp:
		return nil, badConnectionRequest("The static grant is only for provider mcp")
	case body.App != nil || body.Client != nil:
		return nil, badConnectionRequest("A static mcp connection holds its own credential and takes no app or client")
	case hasModelFields(body):
		return nil, badConnectionRequest("preset, protocols, allowedModels, and key are taken only with provider model")
	case body.Resource == nil:
		return nil, badConnectionRequest("A static mcp connection needs resource, the URL of its MCP server")
	}
	resource, err := connection.CanonicalStaticResource(*body.Resource)
	if err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	values, _ := staticValues(body.Token, body.Headers)
	if _, err := connection.ValidateStaticValues(values); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	conn := &connection.Connection{
		Workspace: ws,
		Name:      body.Name,
		Provider:  connection.ProviderMCP,
		Grant:     connection.GrantStatic,
		Resource:  connection.ResourceOrigin(resource),
		// The record refuses these fields, naming them.
		Services:         connectionServices(body.Services),
		Scopes:           valueOf(body.Scopes),
		BoundHosts:       valueOf(body.BoundHosts),
		AllowTokenExport: valueOf(body.AllowTokenExport),
	}
	created, err := a.storeInWorkspace(ctx, ws, conn)
	if err != nil {
		return nil, err
	}
	updated, _, err := a.connectEngine.UpdateStatic(ctx, created, connect.StaticUpdate{Resource: resource, Values: &values})
	if errors.Is(err, connect.ErrStatusNotSaved) {
		return updated, statusNotSaved(err)
	}
	if err != nil {
		if removeErr := a.connectEngine.Remove(context.WithoutCancel(ctx), created); removeErr != nil {
			logger.Warn(ctx, "Failed to remove a static mcp connection whose credential was not saved", tag.Name(created.Name), tag.Error(removeErr))
		}
		return nil, connectionWriteError("save the connection's credential", err)
	}
	return updated, nil
}

// updateStaticConnection changes conn, a static mcp connection: its
// values, which a rotation replaces as a whole, or its resource. The audit
// entry records the host the values went to before a change of it, and
// never a value or the resource past its host.
func (a *API) updateStaticConnection(ctx context.Context, conn *connection.Connection, body *api.UpdateConnectionRequest) (api.Connection, error) {
	if body.Services != nil || body.Scopes != nil || body.BoundHosts != nil || body.AllowTokenExport != nil ||
		body.Protocols != nil || body.AllowedModels != nil || body.Key != nil {
		return api.Connection{}, badConnectionRequest("A static mcp connection takes only resource, token, and headers")
	}
	var u connect.StaticUpdate
	if body.Resource != nil {
		resource, err := connection.CanonicalStaticResource(*body.Resource)
		if err != nil {
			return api.Connection{}, badConnectionRequest(err.Error())
		}
		u.Resource = resource
	}
	if values, ok := staticValues(body.Token, body.Headers); ok {
		if _, err := connection.ValidateStaticValues(values); err != nil {
			return api.Connection{}, badConnectionRequest(err.Error())
		}
		u.Values = &values
	}
	updated, previous, err := a.connectEngine.UpdateStatic(ctx, conn, u)
	statusErr := errors.Is(err, connect.ErrStatusNotSaved)
	switch {
	case errors.Is(err, connection.ErrNotFound):
		return api.Connection{}, errConnectionNotFound
	case err != nil && !statusErr:
		return api.Connection{}, connectionWriteError("update connection", err)
	}
	// The credential is saved, so the change is audited also when its
	// status was not.
	details := a.staticAuditDetails(ctx, updated)
	details["rotated"] = u.Values != nil
	if previous.Resource != updated.Resource {
		details["previous_host"] = staticHost(previous)
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_update", details)
	if statusErr {
		return api.Connection{}, statusNotSaved(err)
	}
	return a.connectionResponse(ctx, updated)
}

// statusNotSaved is the answer to a change whose credential was saved but
// whose status was not: the caller learns both, and the connection stays
// pending until a Test or another change lists its tools.
func statusNotSaved(err error) error {
	return &Error{
		HTTPStatus: http.StatusInternalServerError,
		Code:       api.ErrorCodeInternalError,
		Message:    err.Error() + ". The connection is pending; test it to list its tools again",
	}
}

// staticValues returns the values that a request gives, and whether it
// gives any, which then replace the stored set: headers, or a token that
// is not blank. Only a token of spaces alone is blank, as a blank secret
// is on every PATCH; any other token is kept as given, so that a control
// character in it is refused rather than dropped.
func staticValues(token *string, headers *map[string]string) (connection.StaticValues, bool) {
	var values connection.StaticValues
	if strings.Trim(valueOf(token), " ") != "" {
		values.Token = *token
	}
	if headers != nil {
		values.Headers = make(map[string]string, len(*headers))
		maps.Copy(values.Headers, *headers)
	}
	return values, values.Token != "" || headers != nil
}

// staticAuditDetails returns the audit details of conn, a static mcp
// connection: its host, whether it holds a token, and its header names,
// read from its token state.
func (a *API) staticAuditDetails(ctx context.Context, conn *connection.Connection) map[string]any {
	details := connectionAuditDetails(conn)
	delete(details, "resource")
	details["host"] = staticHost(conn)
	if state, err := storedTokenState(ctx, a.connectionStore, conn); err == nil && state != nil {
		details["token_set"] = state.StaticCredential != nil && state.StaticCredential.Token != ""
		details["header_names"] = nonNil(state.StaticCredential.HeaderNames())
	}
	return details
}

// staticHost returns the host of conn's MCP server, which is all that is
// shown of its URL.
func staticHost(conn *connection.Connection) string {
	u, err := url.Parse(conn.Resource)
	if err != nil {
		return ""
	}
	return u.Host
}

// incompleteStatic reports whether conn is a static mcp connection whose
// create stopped before its credential was written, so it has no URL to
// send to. It is shown as broken, as a create that stopped halfway is, and
// can be removed and added again.
func incompleteStatic(conn *connection.Connection, state *connection.TokenState) bool {
	return conn.Grant == connection.GrantStatic && state != nil && state.StaticCredential == nil
}

// setStaticFields sets what resp shows of a static mcp connection: the
// host of its MCP server, whether it holds a token, and its header names,
// read from state when it is not nil. It shows no value and no part of the
// URL past its host.
func setStaticFields(resp *api.Connection, conn *connection.Connection, state *connection.TokenState) {
	if conn.Grant != connection.GrantStatic {
		return
	}
	resp.Resource = nil
	resp.Host = ptrOf(staticHost(conn))
	var cred *connection.StaticCredential
	if state != nil {
		cred = state.StaticCredential
	}
	tokenSet := cred != nil && cred.Token != ""
	resp.TokenSet = &tokenSet
	headers := []api.ConnectionHeader{}
	for _, name := range cred.HeaderNames() {
		headers = append(headers, api.ConnectionHeader{Name: name, UpdatedAt: cred.UpdatedAt})
	}
	resp.Headers = &headers
}
