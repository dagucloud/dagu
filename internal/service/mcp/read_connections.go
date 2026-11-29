// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// toolsNeedDeveloper explains a connection read without tools.
const toolsNeedDeveloper = "Listing a connection's tools needs developer or above in its workspace."

// connectionView is what dagu_read shows of a connection: never a token,
// client secret, or key.
type connectionView struct {
	Name      string                         `json:"name"`
	Workspace string                         `json:"workspace"`
	Provider  daguapi.ConnectionProviderName `json:"provider"`
	Account   string                         `json:"account,omitempty"`
	Services  []daguapi.ConnectionService    `json:"services"`
	// BoundHosts and Resource tell where a step may send the token, for a
	// with.url beside with.connection.
	BoundHosts   []string                 `json:"boundHosts"`
	Resource     string                   `json:"resource,omitempty"`
	Status       daguapi.ConnectionStatus `json:"status"`
	StatusReason string                   `json:"statusReason,omitempty"`
	// Tools are the tools each MCP service listed when its catalog was
	// last saved. Only the connection target reads them.
	Tools        []daguapi.ConnectionToolServer `json:"tools,omitempty"`
	ToolsOmitted string                         `json:"toolsOmitted,omitempty"`
}

// listConnections returns one page of the connections of one workspace,
// as the Connections page lists them. Without page and perPage it returns
// the first page at the API's default size, so a read never reads every
// connection's status.
func (svc *Service) listConnections(ctx context.Context, workspace, rawQuery string) (map[string]any, error) {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	// Numbers were range-checked, so a value that does not parse is absent.
	number := func(key string) *int {
		n, err := strconv.Atoi(strings.TrimSpace(values.Get(key)))
		if err != nil {
			return nil
		}
		return &n
	}
	page := number("page")
	if page == nil {
		first := 1
		page = &first
	}
	resp, err := svc.api.ListConnections(ctx, daguapi.ListConnectionsRequestObject{
		Params: daguapi.ListConnectionsParams{Workspace: optionalWorkspace(workspace), Page: page, PerPage: number("perPage")},
	})
	if err != nil {
		return nil, connectionReadError(readTargetConnections, err)
	}
	r, ok := resp.(daguapi.ListConnections200JSONResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected connection list response %T", resp)
	}
	items := make([]connectionView, len(r.Connections))
	for i, conn := range r.Connections {
		items[i] = toConnectionView(conn)
	}
	return map[string]any{"items": items, "pagination": r.Pagination}, nil
}

// getConnection returns one connection with the tools of its saved
// catalogs. A caller who may not list tools gets the connection without
// them.
func (svc *Service) getConnection(ctx context.Context, name, workspace string) (connectionView, error) {
	resp, err := svc.api.GetConnection(ctx, daguapi.GetConnectionRequestObject{
		Name:   name,
		Params: daguapi.GetConnectionParams{Workspace: optionalWorkspace(workspace)},
	})
	if err != nil {
		return connectionView{}, connectionReadError(readTargetConnection, err)
	}
	r, ok := resp.(daguapi.GetConnection200JSONResponse)
	if !ok {
		return connectionView{}, fmt.Errorf("unexpected connection response %T", resp)
	}
	view := toConnectionView(daguapi.Connection(r))
	tools, err := svc.api.StoredConnectionTools(ctx, name, optionalWorkspace(workspace))
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok && apiErr.HTTPStatus == http.StatusForbidden {
		view.ToolsOmitted = toolsNeedDeveloper
		return view, nil
	}
	if err != nil {
		return connectionView{}, connectionReadError(readTargetConnection, err)
	}
	view.Tools = tools
	return view, nil
}

// connectionReadError reports an unknown or hidden connection or
// workspace as not found, so the read tool does not look for DAG names
// that resemble it.
func connectionReadError(target string, err error) error {
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok && apiErr.HTTPStatus == http.StatusNotFound {
		return resourceNotFoundReadError(readInput{Target: target}, apiErr.Message)
	}
	return err
}

func toConnectionView(conn daguapi.Connection) connectionView {
	view := connectionView{
		Name:       conn.Name,
		Workspace:  conn.Workspace,
		Provider:   conn.Provider,
		Services:   conn.Services,
		BoundHosts: conn.BoundHosts,
		Status:     conn.Status,
	}
	if conn.Resource != nil {
		view.Resource = *conn.Resource
	}
	if conn.Account != nil {
		view.Account = *conn.Account
	}
	if conn.StatusReason != nil {
		view.StatusReason = *conn.StatusReason
	}
	return view
}

// optionalWorkspace returns nil for an omitted workspace, which the API
// reads as global.
func optionalWorkspace(workspace string) *string {
	if workspace == "" {
		return nil
	}
	return &workspace
}
