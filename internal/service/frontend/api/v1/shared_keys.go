// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

// errSharedKeyClientFields refuses a field of an OAuth client on a shared
// key.
var errSharedKeyClientFields = badConnectionRequest("A shared key takes name, preset, protocols, modelsUrl, and key, and none of the fields of an OAuth client")

// createSharedKey creates the shared key that body describes: an app of the
// provider model that holds one key with its endpoints.
func (a *API) createSharedKey(ctx context.Context, body *api.CreateOAuthAppRequest) (api.CreateOAuthAppResponseObject, error) {
	if body.ClientFile != nil || body.ClientId != nil || body.ClientSecret != nil || body.ClientType != nil || body.Agent != nil ||
		body.Endpoints != nil || body.Pkce != nil || body.TokenAuth != nil || body.AuthorizationParams != nil {
		return nil, errSharedKeyClientFields
	}
	key := strings.TrimSpace(valueOf(body.Key))
	if key == "" {
		return nil, badConnectionRequest("A shared key needs key")
	}
	if err := connection.ValidateKey(key); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	preset := valueOf(body.Preset)
	endpoints, err := connection.PresetEndpoints(preset, modelEndpoints(body.Protocols))
	if err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	modelsURL, err := customModelsURL(preset, body.ModelsUrl)
	if err != nil {
		return nil, err
	}
	cred := &connection.ModelCredential{Key: key, Endpoints: endpoints, KeyUpdatedAt: time.Now().UTC()}
	settings := &connection.ModelSettings{Preset: preset, Protocols: connection.ModelProtocols(endpoints)}
	if modelsURL != nil {
		cred.ModelsURL = *modelsURL
		settings.CustomModels = modelsURL.Shown()
	}
	created, err := a.connectionStore.CreateApp(ctx, &connection.App{
		Name: body.Name, Provider: connection.ProviderModel, Model: settings, ModelCredential: cred,
	})
	if err != nil {
		return nil, connectionWriteError("create shared key", err)
	}
	details := sharedKeyAuditDetails(created)
	details["key_set"] = true
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_create", details)
	a.refreshModels(connection.SharedKeyConnection(created))
	return api.CreateOAuthApp201JSONResponse(toOAuthAppResponse(created)), nil
}

// updateSharedKey changes current, a shared key: its name, protocols,
// models URL, or key. The audit entry records the origins that the key went
// to before a change of them, and never the key.
func (a *API) updateSharedKey(ctx context.Context, current *connection.App, body *api.UpdateOAuthAppRequest) (api.UpdateOAuthAppResponseObject, error) {
	if body.ClientId != nil || body.ClientSecret != nil || body.ClientType != nil || body.Agent != nil || body.Endpoints != nil ||
		body.Pkce != nil || body.TokenAuth != nil || body.AuthorizationParams != nil {
		return nil, errSharedKeyClientFields
	}
	// The preset never changes, so the one read before the change holds.
	preset := current.Model.Preset
	u := connect.ModelUpdate{Key: strings.TrimSpace(valueOf(body.Key))}
	if body.Protocols != nil {
		endpoints, err := connection.PresetEndpoints(preset, modelEndpoints(body.Protocols))
		if err != nil {
			return nil, badConnectionRequest(err.Error())
		}
		u.Endpoints = endpoints
	}
	if body.ModelsUrl != nil {
		modelsURL, err := customModelsURL(preset, body.ModelsUrl)
		if err != nil {
			return nil, err
		}
		u.ModelsURL = modelsURL
	}
	change, err := a.connectEngine.UpdateSharedKey(ctx, current.ID, strings.TrimSpace(valueOf(body.Name)), u)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, connectionWriteError("update shared key", err)
	}
	updated := change.Updated
	details := sharedKeyAuditDetails(updated)
	details["key_set"] = u.Key != ""
	if before := sharedKeyOrigins(change.Previous); change.ModelsURLChanged || !maps.Equal(before, sharedKeyOrigins(updated)) {
		details["previous_origins"] = before
	}
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_update", details)
	if change.Previous.Status == connection.AppStatusInvalid && updated.Status == connection.AppStatusOK && a.connectionStatus != nil {
		a.connectionStatus(context.WithoutCancel(ctx), broker.StatusChange{
			App:     updated.ID,
			AppFrom: connection.AppStatusInvalid,
			AppTo:   connection.AppStatusOK,
		})
	}
	if change.Written {
		a.refreshModels(connection.SharedKeyConnection(updated))
	}
	return api.UpdateOAuthApp200JSONResponse(toOAuthAppResponse(updated)), nil
}

// ShareOAuthApp creates, in each project that the request names, a
// connection of the shared key's name on the key. A project whose
// connection of that name is already on the key keeps it. A project that
// does not exist, or has another connection of that name, refuses the whole
// request before any create; the conflict names each such project. A create that fails stops the share
// and leaves the connections created before it, which a repeated request
// keeps.
func (a *API) ShareOAuthApp(ctx context.Context, request api.ShareOAuthAppRequestObject) (api.ShareOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil || len(body.Projects) == 0 {
		return nil, badConnectionRequest("projects names at least one project")
	}
	app, err := a.connectionStore.GetApp(ctx, request.AppId)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	if !app.Provider.HoldsModelKey() {
		return nil, badConnectionRequest(fmt.Sprintf("OAuth app %q is no shared key; only a shared key is shared", app.Name))
	}
	owners, err := a.shareOwners(body.Projects)
	if err != nil {
		return nil, err
	}
	pending, err := a.unsharedOwners(ctx, app, owners)
	if err != nil {
		return nil, err
	}
	resp := api.ShareOAuthApp200JSONResponse{Projects: []string{}}
	for _, owner := range pending {
		if err := a.shareWith(ctx, app, owner); err != nil {
			return nil, err
		}
		resp.Projects = append(resp.Projects, a.ownerToAPI(owner))
	}
	details := sharedKeyAuditDetails(app)
	details["projects"] = resp.Projects
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_share", details)
	return resp, nil
}

// shareOwners returns the connection owners that names give, without
// repeats: projects while projects are on, and otherwise workspaces, global
// for DAGs without a workspace label.
func (a *API) shareOwners(names []string) ([]string, error) {
	owners := make([]string, 0, len(names))
	for _, name := range names {
		owner := strings.TrimSpace(name)
		if a.connectionProject() == "" {
			var err error
			if owner, err = parseConnectionWorkspace(&owner); err != nil {
				return nil, err
			}
		} else if owner == "" {
			return nil, badConnectionRequest("a project name is empty")
		}
		if !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
	}
	return owners, nil
}

// unsharedOwners returns the owners that have no connection on app yet. An
// owner that does not exist, or has another connection of app's name,
// refuses the share.
func (a *API) unsharedOwners(ctx context.Context, app *connection.App, owners []string) ([]string, error) {
	var pending, taken []string
	for _, owner := range owners {
		if err := a.requireWorkspaceExists(ctx, owner); err != nil {
			return nil, err
		}
		conn, err := a.connectionStore.Get(ctx, connection.Key{Workspace: owner, Name: app.Name})
		switch {
		case errors.Is(err, connection.ErrNotFound):
			pending = append(pending, owner)
		case err != nil:
			return nil, fmt.Errorf("failed to read connection %q of %s: %w", app.Name, a.ownerToAPI(owner), err)
		case conn.App != app.ID:
			taken = append(taken, a.ownerToAPI(owner))
		}
	}
	if len(taken) > 0 {
		return nil, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeAlreadyExists,
			Message:    fmt.Sprintf("Connection %q already exists in %s. Remove it there first, or rename the shared key", app.Name, strings.Join(taken, ", ")),
		}
	}
	return pending, nil
}

// shareWith creates the connection on app in owner, connected at once. A
// connection whose status write fails is removed again.
func (a *API) shareWith(ctx context.Context, app *connection.App, owner string) error {
	conn := &connection.Connection{
		Workspace: owner, Name: app.Name, Provider: connection.ProviderModel, App: app.ID, Grant: connection.GrantAPIKey,
	}
	conn.UseSharedKey(app)
	created, err := a.storeInWorkspace(ctx, owner, conn)
	if err != nil {
		if apiErr, ok := errors.AsType[*Error](err); ok && apiErr.Code == api.ErrorCodeAlreadyExists {
			return &Error{HTTPStatus: apiErr.HTTPStatus, Code: apiErr.Code, Message: fmt.Sprintf("Connection %q already exists in %s", app.Name, a.ownerToAPI(owner))}
		}
		return err
	}
	if err := a.connectEngine.ConnectSharedKey(ctx, created); err != nil {
		if removeErr := a.connectEngine.Remove(context.WithoutCancel(ctx), created); removeErr != nil {
			logger.Warn(ctx, "Failed to remove a connection on a shared key that did not connect", tag.Name(created.Name), tag.Error(removeErr))
		}
		return fmt.Errorf("connection %q of %s: %w", app.Name, a.ownerToAPI(owner), err)
	}
	return nil
}

// ownerToAPI names owner as requests name it: a project while projects are
// on, and otherwise a workspace, or global.
func (a *API) ownerToAPI(owner string) string {
	if a.connectionProject() != "" {
		return owner
	}
	return connectionWorkspaceToAPI(owner)
}

// setSharedKeyFields sets what resp shows of app when it is a shared key:
// its preset, origins, auth forms, models URL's origin and protocol, and
// when its key was set.
func setSharedKeyFields(resp *api.OAuthApp, app *connection.App) {
	if !app.Provider.HoldsModelKey() || app.Model == nil {
		return
	}
	// The response of a connection carries the same fields.
	var shown api.Connection
	setModelFields(&shown, &connection.Connection{Model: app.Model}, &connection.TokenState{ModelCredential: app.ModelCredential})
	resp.Preset, resp.Protocols, resp.ModelsUrl = shown.Preset, shown.Protocols, shown.ModelsUrl
	resp.KeySet, resp.KeyUpdatedAt = shown.KeySet, shown.KeyUpdatedAt
}

// sharedKeyOrigins returns the origin of each protocol of app and of its
// models URL.
func sharedKeyOrigins(app *connection.App) map[string]string {
	return modelOrigins(&connection.Connection{Model: app.Model})
}

// sharedKeyAuditDetails names app, a shared key, with its preset and
// origins, and never its key.
func sharedKeyAuditDetails(app *connection.App) map[string]any {
	details := map[string]any{
		"id":       app.ID,
		"name":     app.Name,
		"provider": string(app.Provider),
		"origins":  sharedKeyOrigins(app),
	}
	if app.Model != nil {
		details["preset"] = app.Model.Preset
	}
	return details
}
