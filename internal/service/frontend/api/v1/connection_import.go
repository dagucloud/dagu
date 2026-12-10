// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

// ImportConnection creates a connected oauth2 connection from an existing
// refresh token, with no consent.
func (a *API) ImportConnection(ctx context.Context, request api.ImportConnectionRequestObject) (api.ImportConnectionResponseObject, error) {
	ws, err := a.connectionWorkspace(ctx, request.Params.Workspace, auth.Role.CanManageAudit)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	refreshToken := strings.TrimSpace(valueOf(body.RefreshToken))
	if refreshToken == "" {
		return nil, badConnectionRequest("refreshToken is required")
	}
	grant := connection.GrantAuthorizationCode
	if body.Grant != nil {
		grant = connection.Grant(*body.Grant)
	}
	create := &api.CreateConnectionRequest{
		Name:       request.Name,
		App:        &body.App,
		Services:   []api.ConnectionServiceRequest{},
		Scopes:     &body.Scopes,
		BoundHosts: &body.BoundHosts,
	}
	conn := &connection.Connection{
		Workspace:  ws,
		Name:       request.Name,
		Provider:   connection.ProviderOAuth2,
		App:        body.App,
		Grant:      grant,
		Scopes:     body.Scopes,
		BoundHosts: body.BoundHosts,
	}
	// Everything that can refuse the connection is checked under the
	// import lock before the fetch, since a provider that rotates the token
	// spends it there, and an import that waited for the lock may find its
	// name taken.
	precheck := func(ctx context.Context) error {
		return a.checkImport(ctx, ws, create, grant)
	}
	result, err := a.connectEngine.Import(ctx, conn, refreshToken, precheck, func(ctx context.Context) (*connection.Connection, error) {
		return a.createConnection(ctx, ws, create, grant, nil)
	})
	if err != nil {
		return nil, importError(err)
	}
	a.attentionChanged()
	resp, err := a.connectionResponse(ctx, result.Connection)
	details := connectionAuditDetails(result.Connection)
	details["account"] = valueOf(resp.Account)
	a.logAudit(ctx, audit.CategoryConnection, "connection_import", details)
	if err != nil {
		return nil, err
	}
	return api.ImportConnection201JSONResponse{Connection: resp, Duplicates: nonNil(result.Duplicates)}, nil
}

// checkImport refuses an import into ws that create, for grant, describes
// before its token fetch: the name is invalid or taken, the app is not an
// oauth2 app that a connection of grant can use, or a field is invalid.
// The create that follows the fetch checks again.
func (a *API) checkImport(ctx context.Context, ws string, create *api.CreateConnectionRequest, grant connection.Grant) error {
	key := connection.Key{Workspace: ws, Name: create.Name}
	if err := key.Validate(); err != nil {
		return badConnectionRequest(err.Error())
	}
	if err := a.requireWorkspaceExists(ctx, ws); err != nil {
		return err
	}
	_, err := a.connectionStore.Get(ctx, key)
	if err == nil {
		return errConnectionExists(create.Name)
	}
	if !errors.Is(err, connection.ErrNotFound) {
		return fmt.Errorf("failed to read connection: %w", err)
	}
	app, err := a.connectionApp(ctx, create, grant, nil)
	if err != nil {
		return err
	}
	if app.Provider != connection.ProviderOAuth2 {
		return badConnectionRequest(fmt.Sprintf("OAuth app %q is a %s app; an import takes an %s app", app.Name, app.Provider, connection.ProviderOAuth2))
	}
	return validateConnectionFields(&connection.Connection{
		Workspace:  ws,
		Name:       create.Name,
		Provider:   app.Provider,
		App:        app.ID,
		Grant:      grant,
		Scopes:     valueOf(create.Scopes),
		BoundHosts: valueOf(create.BoundHosts),
	})
}

// importError maps an import's failure to its API error.
func importError(err error) error {
	if errors.Is(err, connect.ErrTokenHeld) {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error() + ". Each connection needs its own grant: sign in with 'dagu connection add' instead",
		}
	}
	if errors.Is(err, connection.ErrInvalid) {
		return badConnectionRequest(err.Error())
	}
	return connectError(err)
}
