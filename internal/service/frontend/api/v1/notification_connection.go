// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// notificationConnectionPath is the API path of the notification
// connection, below which its connect sessions are.
const notificationConnectionPath = "notification-settings/connection"

// requireNotificationConnectionAccess checks that the caller may manage the
// notification connection: whoever may change the notification settings.
func (a *API) requireNotificationConnectionAccess(ctx context.Context) error {
	if a.connectionStore == nil || a.connectEngine == nil {
		return errConnectionsUnavailable
	}
	return a.requireChannelManagement(ctx)
}

// notificationConnection returns the notification connection, for a caller
// who may manage it.
func (a *API) notificationConnection(ctx context.Context) (*connection.Connection, error) {
	if err := a.requireNotificationConnectionAccess(ctx); err != nil {
		return nil, err
	}
	conn, err := a.connectionStore.Get(ctx, connection.NotificationKey())
	if errors.Is(err, connection.ErrNotFound) {
		return nil, errConnectionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the notification connection: %w", err)
	}
	return conn, nil
}

// GetNotificationConnection returns the notification connection.
func (a *API) GetNotificationConnection(ctx context.Context, _ api.GetNotificationConnectionRequestObject) (api.GetNotificationConnectionResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := a.connectionResponse(ctx, conn)
	if err != nil {
		return nil, err
	}
	return api.GetNotificationConnection200JSONResponse(resp), nil
}

// CreateNotificationConnection creates the notification connection, pending,
// on an oauth2 app. A client_credentials connection fetches its token at
// once.
func (a *API) CreateNotificationConnection(ctx context.Context, request api.CreateNotificationConnectionRequestObject) (api.CreateNotificationConnectionResponseObject, error) {
	if err := a.requireNotificationConnectionAccess(ctx); err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	grant := connection.GrantAuthorizationCode
	if body.Grant != nil {
		grant = connection.Grant(*body.Grant)
	}
	// The settings page signs in through a redirect, which a device code
	// grant has none of.
	if grant != connection.GrantAuthorizationCode && grant != connection.GrantClientCredentials {
		return nil, badConnectionRequest(fmt.Sprintf("The notification connection takes the %s or %s grant", connection.GrantAuthorizationCode, connection.GrantClientCredentials))
	}
	// A client_credentials token acts as the app itself, so only an admin
	// decides where it goes (Spec 107 §Permissions).
	if grant == connection.GrantClientCredentials {
		if err := a.requireAdmin(ctx); err != nil {
			return nil, err
		}
	}
	app, err := a.connectionStore.GetApp(ctx, body.App)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, badConnectionRequest(fmt.Sprintf("OAuth app %q not found", body.App))
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	if app.Provider != connection.ProviderOAuth2 {
		return nil, badConnectionRequest(fmt.Sprintf("The notification connection takes an %s app, and %q is a %s app", connection.ProviderOAuth2, app.Name, app.Provider))
	}
	if err := connectableApp(app, grant); err != nil {
		return nil, err
	}
	conn := &connection.Connection{
		Name:       connection.NotificationName,
		Provider:   app.Provider,
		App:        app.ID,
		Grant:      grant,
		Scopes:     body.Scopes,
		BoundHosts: body.BoundHosts,
	}
	if err := validateConnectionFields(conn); err != nil {
		return nil, err
	}
	created, err := a.connectionStore.Create(ctx, conn)
	if errors.Is(err, connection.ErrAlreadyExists) {
		return nil, errConnectionExists(connection.NotificationName)
	}
	if err != nil {
		return nil, connectionWriteError("create the notification connection", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_create", connectionAuditDetails(created))
	if created.Grant == connection.GrantClientCredentials {
		a.auditTokenFetch(ctx, created, a.connectEngine.Fetch(ctx, created))
	}
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateNotificationConnection201JSONResponse(resp), nil
}

// DeleteNotificationConnection removes the notification connection.
func (a *API) DeleteNotificationConnection(ctx context.Context, _ api.DeleteNotificationConnectionRequestObject) (api.DeleteNotificationConnectionResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.removeConnection(ctx, conn); err != nil {
		return nil, err
	}
	return api.DeleteNotificationConnection204Response{}, nil
}

// StartNotificationConnectionAuthorization starts a connect or reconnect of
// the notification connection.
func (a *API) StartNotificationConnectionAuthorization(ctx context.Context, request api.StartNotificationConnectionAuthorizationRequestObject) (api.StartNotificationConnectionAuthorizationResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	start, err := a.startAuthorization(ctx, conn, valueOf(request.Body))
	if err != nil {
		return nil, err
	}
	return api.StartNotificationConnectionAuthorization200JSONResponse(start), nil
}

// GetNotificationConnectionAuthorization returns the status of a connect
// session of the notification connection.
func (a *API) GetNotificationConnectionAuthorization(ctx context.Context, request api.GetNotificationConnectionAuthorizationRequestObject) (api.GetNotificationConnectionAuthorizationResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	status, err := a.authorizationStatus(ctx, conn, request.Params.Session)
	if err != nil {
		return nil, err
	}
	return api.GetNotificationConnectionAuthorization200JSONResponse(status), nil
}

// CompleteNotificationConnectionAuthorization completes a loopback or paste
// session of the notification connection.
func (a *API) CompleteNotificationConnectionAuthorization(ctx context.Context, request api.CompleteNotificationConnectionAuthorizationRequestObject) (api.CompleteNotificationConnectionAuthorizationResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.completeAuthorization(ctx, conn, request.Body); err != nil {
		return nil, err
	}
	return api.CompleteNotificationConnectionAuthorization204Response{}, nil
}

// ConfirmNotificationConnectionAuthorization makes the tokens of the
// starter's session of the notification connection live.
func (a *API) ConfirmNotificationConnectionAuthorization(ctx context.Context, request api.ConfirmNotificationConnectionAuthorizationRequestObject) (api.ConfirmNotificationConnectionAuthorizationResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := a.confirmAuthorization(ctx, conn, request.Body)
	if err != nil {
		return nil, err
	}
	return api.ConfirmNotificationConnectionAuthorization200JSONResponse(resp), nil
}

// CancelNotificationConnectionAuthorization fails a connect session of the
// notification connection.
func (a *API) CancelNotificationConnectionAuthorization(ctx context.Context, request api.CancelNotificationConnectionAuthorizationRequestObject) (api.CancelNotificationConnectionAuthorizationResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.cancelAuthorization(ctx, conn, request.Params.Session); err != nil {
		return nil, err
	}
	return api.CancelNotificationConnectionAuthorization204Response{}, nil
}

// FetchNotificationConnectionToken fetches a new token of a
// client_credentials notification connection, which only an admin may.
func (a *API) FetchNotificationConnectionToken(ctx context.Context, _ api.FetchNotificationConnectionTokenRequestObject) (api.FetchNotificationConnectionTokenResponseObject, error) {
	conn, err := a.notificationConnection(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	resp, err := a.fetchToken(ctx, conn)
	if err != nil {
		return nil, err
	}
	return api.FetchNotificationConnectionToken200JSONResponse(resp), nil
}
