// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

var errOAuthAppNotFound = &Error{
	HTTPStatus: http.StatusNotFound,
	Code:       api.ErrorCodeNotFound,
	Message:    "OAuth app not found",
}

// ListOAuthApps lists every app, without secrets.
func (a *API) ListOAuthApps(ctx context.Context, _ api.ListOAuthAppsRequestObject) (api.ListOAuthAppsResponseObject, error) {
	if err := a.requireOAuthAppRead(ctx); err != nil {
		return nil, err
	}
	apps, err := a.connectionStore.ListApps(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list OAuth apps: %w", err)
	}
	resp := api.ListOAuthApps200JSONResponse{Apps: make([]api.OAuthApp, len(apps))}
	for i, app := range apps {
		resp.Apps[i] = toOAuthAppResponse(app)
	}
	return resp, nil
}

// CreateOAuthApp registers a client from its fields or from the client file
// its provider issued.
func (a *API) CreateOAuthApp(ctx context.Context, request api.CreateOAuthAppRequestObject) (api.CreateOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	provider := connection.Provider(body.Provider)
	if provider.HoldsModelKey() {
		return a.createSharedKey(ctx, body)
	}
	if body.Preset != nil || body.Protocols != nil || body.ModelsUrl != nil || body.Key != nil {
		return nil, badConnectionRequest("preset, protocols, modelsUrl, and key are taken only with provider model")
	}
	app := &connection.App{
		Provider:     provider,
		Kind:         connection.AppKindBYO,
		ClientID:     valueOf(body.ClientId),
		ClientSecret: valueOf(body.ClientSecret),
		ClientType:   connection.ClientType(valueOf(body.ClientType)),
	}
	if file := valueOf(body.ClientFile); file != "" {
		if body.ClientId != nil || body.ClientSecret != nil || body.ClientType != nil {
			return nil, badConnectionRequest("A client file replaces clientId, clientSecret, and clientType")
		}
		// The provider checks that the client lists the redirect URI this
		// server would register.
		parsed, err := a.connectEngine.ParseClientFile(provider, []byte(file), connect.RedirectOptions{PublicURL: a.usablePublicURL(ctx)})
		if err != nil {
			return nil, badConnectionRequest(err.Error())
		}
		app = parsed
	}
	app.Name = body.Name
	app.CallbackURI = a.localCallback(ctx, app.ClientType)
	app.Agent = valueOf(body.Agent)
	app.Endpoints = mergeEndpoints(nil, body.Endpoints)
	app.DisablePKCE = body.Pkce != nil && !*body.Pkce
	app.TokenAuth = connection.TokenAuth(valueOf(body.TokenAuth))
	app.AuthorizationParams = valueOf(body.AuthorizationParams)
	if err := app.CheckAuthorizeQuery(); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	created, err := a.connectionStore.CreateApp(ctx, app)
	if err != nil {
		return nil, connectionWriteError("create OAuth app", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_create", oauthAppAuditDetails(created, false))
	return api.CreateOAuthApp201JSONResponse(toOAuthAppResponse(created)), nil
}

// GetOAuthApp returns one app, without its secret.
func (a *API) GetOAuthApp(ctx context.Context, request api.GetOAuthAppRequestObject) (api.GetOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppRead(ctx); err != nil {
		return nil, err
	}
	app, err := a.connectionStore.GetApp(ctx, request.AppId)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	return api.GetOAuthApp200JSONResponse(toOAuthAppResponse(app)), nil
}

// UpdateOAuthApp changes the fields a request sets. A blank secret keeps
// the stored one. The store returns an invalid app to ok when its client
// ID or secret changes, and that return is reported.
func (a *API) UpdateOAuthApp(ctx context.Context, request api.UpdateOAuthAppRequestObject) (api.UpdateOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	current, err := a.connectionStore.GetApp(ctx, request.AppId)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	// A shared key never becomes a client, nor a client a shared key.
	if current.Provider.HoldsModelKey() {
		return a.updateSharedKey(ctx, current, body)
	}
	if body.Protocols != nil || body.ModelsUrl != nil || body.Key != nil {
		return nil, badConnectionRequest("protocols, modelsUrl, and key are taken only by a shared key")
	}
	var (
		secretChanged bool
		wasInvalid    bool
	)
	updated, err := a.connectionStore.UpdateApp(ctx, request.AppId, func(app *connection.App) error {
		// The authorization code connections on an app need its client
		// type, which they were created for.
		if body.ClientType != nil && connection.ClientType(*body.ClientType) != app.ClientType {
			if err := a.requireAppUnused(ctx, app, "change its client type"); err != nil {
				return err
			}
		}
		secretChanged = false
		wasInvalid = app.Status == connection.AppStatusInvalid
		if body.Name != nil {
			app.Name = *body.Name
		}
		if body.ClientId != nil {
			app.ClientID = *body.ClientId
		}
		if secret := valueOf(body.ClientSecret); strings.TrimSpace(secret) != "" {
			secretChanged = secret != app.ClientSecret
			app.ClientSecret = secret
		}
		if body.ClientType != nil && connection.ClientType(*body.ClientType) != app.ClientType {
			app.ClientType = connection.ClientType(*body.ClientType)
			app.CallbackURI = a.localCallback(ctx, app.ClientType)
		}
		if body.Agent != nil {
			app.Agent = *body.Agent
		}
		before := app.Endpoints
		app.Endpoints = mergeEndpoints(app.Endpoints, body.Endpoints)
		if authorizeURL(before) != authorizeURL(app.Endpoints) {
			if err := app.CheckAuthorizeQuery(); err != nil {
				return err
			}
		}
		if body.Pkce != nil {
			app.DisablePKCE = !*body.Pkce
		}
		if body.TokenAuth != nil {
			app.TokenAuth = connection.TokenAuth(*body.TokenAuth)
		}
		if body.AuthorizationParams != nil {
			app.AuthorizationParams = *body.AuthorizationParams
		}
		return nil
	})
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, connectionWriteError("update OAuth app", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_update", oauthAppAuditDetails(updated, secretChanged))
	if wasInvalid && updated.Status == connection.AppStatusOK && a.connectionStatus != nil {
		a.connectionStatus(context.WithoutCancel(ctx), broker.StatusChange{
			App:     updated.ID,
			AppFrom: connection.AppStatusInvalid,
			AppTo:   connection.AppStatusOK,
		})
	}
	return api.UpdateOAuthApp200JSONResponse(toOAuthAppResponse(updated)), nil
}

// DeleteOAuthApp deletes an app that no connection uses.
func (a *API) DeleteOAuthApp(ctx context.Context, request api.DeleteOAuthAppRequestObject) (api.DeleteOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	app, err := a.connectionStore.GetApp(ctx, request.AppId)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	if err := a.requireAppUnused(ctx, app, "delete it"); err != nil {
		return nil, err
	}
	err = a.connectionStore.DeleteApp(ctx, app.ID)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	// A connection created after the check above, which the error names
	// when it is still there.
	if errors.Is(err, connection.ErrAppInUse) {
		if usedErr := a.requireAppUnused(ctx, app, "delete it"); usedErr != nil {
			return nil, usedErr
		}
		return nil, &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: fmt.Sprintf("Shared key %q is in use. Try again", app.Name)}
	}
	if errors.Is(err, namespace.ErrLifecycleBusy) {
		return nil, namespaceError(err)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to delete OAuth app: %w", err)
	}
	details := oauthAppAuditDetails(app, false)
	if app.Provider.HoldsModelKey() {
		details = sharedKeyAuditDetails(app)
	}
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_delete", details)
	return api.DeleteOAuthApp204Response{}, nil
}

// requireAppUnused refuses to act on app while a connection uses it, naming
// the connections. Every connection is read, so one that cannot be read
// refuses the action rather than being left on a changed or missing app.
func (a *API) requireAppUnused(ctx context.Context, app *connection.App, action string) error {
	conns, err := a.connectionStore.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to list the connections of OAuth app %q: %w", app.Name, err)
	}
	var users []string
	for _, conn := range conns {
		if conn.App == app.ID {
			users = append(users, connectionLabel(conn))
		}
	}
	if len(users) == 0 {
		return nil
	}
	noun := "OAuth app"
	if app.Provider.HoldsModelKey() {
		noun = "Shared key"
	}
	return &Error{
		HTTPStatus: http.StatusConflict,
		Code:       api.ErrorCodeConflict,
		Message:    fmt.Sprintf("%s %q is used by connections %s. Remove them first to %s", noun, app.Name, strings.Join(users, ", "), action),
	}
}

// requireOAuthAppRead allows those who may change the notification
// settings, developer or above, and those who manage connections in some
// workspace, or, while namespaces are on, in some namespace.
func (a *API) requireOAuthAppRead(ctx context.Context) error {
	if a.connectionStore == nil || a.connectEngine == nil {
		return errConnectionsUnavailable
	}
	if err := a.requireDeveloperOrAbove(ctx); !errors.Is(err, errInsufficientPermissions) {
		return err
	}
	user, _ := auth.UserFromContext(ctx)
	if a.config != nil && a.config.NamespacesEnabled {
		for _, grant := range user.NamespaceGrants {
			if grant.Role.CanManageAudit() {
				return nil
			}
		}
		return errInsufficientPermissions
	}
	for _, grant := range auth.NormalizeWorkspaceAccess(user.WorkspaceAccess).Grants {
		if grant.Role.CanManageAudit() {
			return nil
		}
	}
	return errInsufficientPermissions
}

func (a *API) requireOAuthAppWrite(ctx context.Context) error {
	if a.connectionStore == nil || a.connectEngine == nil {
		return errConnectionsUnavailable
	}
	return a.requireAdmin(ctx)
}

func toOAuthAppResponse(app *connection.App) api.OAuthApp {
	resp := api.OAuthApp{
		Id:                     app.ID,
		Name:                   app.Name,
		Provider:               api.ConnectionProviderName(app.Provider),
		Kind:                   ptrOf(api.OAuthAppKind(app.Kind)),
		ClientId:               ptrOf(app.ClientID),
		ClientType:             ptrOf(api.OAuthClientType(app.ClientType)),
		CallbackUri:            ptrOf(app.CallbackURI),
		Agent:                  app.Agent,
		Endpoints:              toAppEndpoints(app.Endpoints),
		Pkce:                   !app.DisablePKCE,
		TokenAuth:              toTokenAuth(app),
		AuthorizationParams:    toAuthorizationParams(app.AuthorizationParams),
		Status:                 api.OAuthAppStatus(app.Status),
		StatusReason:           ptrOf(app.StatusReason),
		ClientSecretConfigured: app.ClientSecret != "",
		CreatedAt:              app.CreatedAt,
		UpdatedAt:              app.UpdatedAt,
	}
	setSharedKeyFields(&resp, app)
	return resp
}

// mergeEndpoints returns stored with each URL that e gives in place of
// its own, as every field of a change does: an empty URL clears it, and one
// that e leaves out stays. A nil e keeps stored.
func mergeEndpoints(stored *connection.Endpoints, e *api.OAuthAppEndpoints) *connection.Endpoints {
	if e == nil {
		return stored
	}
	var merged connection.Endpoints
	if stored != nil {
		merged = *stored
	}
	for _, field := range []struct{ dst, src *string }{
		{&merged.Authorize, e.AuthorizeUrl},
		{&merged.Token, e.TokenUrl},
		{&merged.Revoke, e.RevokeUrl},
		{&merged.Device, e.DeviceUrl},
	} {
		if field.src != nil {
			*field.dst = strings.TrimSpace(*field.src)
		}
	}
	return &merged
}

// toTokenAuth returns how an oauth2 or mcp app's client sends its secret,
// with the default filled in, or nil for an app of another provider.
func toTokenAuth(app *connection.App) *api.OAuthTokenAuth {
	if app.Provider != connection.ProviderOAuth2 && app.Provider != connection.ProviderMCP {
		return nil
	}
	auth := api.OAuthTokenAuth(cmp.Or(app.TokenAuth, connection.TokenAuthBasic))
	return &auth
}

// authorizeURL returns the authorize URL of e, or "".
func authorizeURL(e *connection.Endpoints) string {
	if e == nil {
		return ""
	}
	return e.Authorize
}

func toAuthorizationParams(params map[string]string) *api.OAuthAuthorizationParams {
	if len(params) == 0 {
		return nil
	}
	out := api.OAuthAuthorizationParams(params)
	return &out
}

func toAppEndpoints(e *connection.Endpoints) *api.OAuthAppEndpoints {
	if e == nil {
		return nil
	}
	return &api.OAuthAppEndpoints{
		AuthorizeUrl: ptrOf(e.Authorize),
		TokenUrl:     ptrOf(e.Token),
		RevokeUrl:    ptrOf(e.Revoke),
		DeviceUrl:    ptrOf(e.Device),
	}
}

// connectionLabel names conn with its workspace, since names repeat across
// workspaces.
func connectionLabel(conn *connection.Connection) string {
	if conn.Workspace == "" {
		return conn.Name + " (notifications)"
	}
	return connectionWorkspaceToAPI(conn.Workspace) + "/" + conn.Name
}

func oauthAppAuditDetails(app *connection.App, secretChanged bool) map[string]any {
	details := map[string]any{
		"id":                    app.ID,
		"name":                  app.Name,
		"provider":              string(app.Provider),
		"client_id":             app.ClientID,
		"client_type":           string(app.ClientType),
		"agent":                 app.Agent,
		"pkce":                  !app.DisablePKCE,
		"token_auth":            string(app.TokenAuth),
		"client_secret_changed": secretChanged,
	}
	if len(app.AuthorizationParams) > 0 {
		details["authorization_params"] = app.AuthorizationParams
	}
	if e := app.Endpoints; e != nil {
		details["endpoints"] = map[string]string{"authorize": e.Authorize, "token": e.Token, "revoke": e.Revoke, "device": e.Device, "issuer": e.Issuer}
	}
	return details
}
