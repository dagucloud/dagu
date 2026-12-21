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
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/namespace"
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
	if before := sharedKeyOrigins(change.Previous); change.ModelsURLChanged || change.EndpointsChanged || !maps.Equal(before, sharedKeyOrigins(updated)) {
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

// ShareOAuthApp creates, in each namespace that the request names, or with
// all in every namespace, a connection of the shared key's name on the key,
// as the store's ShareApp does. A namespace with a connection of that name
// refuses the whole request, naming each such namespace.
func (a *API) ShareOAuthApp(ctx context.Context, request api.ShareOAuthAppRequestObject) (api.ShareOAuthAppResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	var names []string
	var all bool
	if body := request.Body; body != nil {
		names, all = valueOf(body.Namespaces), valueOf(body.All)
		// Clients of releases with projects name the list projects.
		if legacy := valueOf(body.Projects); body.Projects != nil {
			if body.Namespaces != nil && !slices.Equal(names, legacy) {
				return nil, badConnectionRequest("Share takes namespaces or its old name projects, not two different lists")
			}
			names = legacy
		}
	}
	if all == (len(names) > 0) {
		return nil, badConnectionRequest("Share takes either namespaces or all")
	}
	app, err := a.sharedKey(ctx, request.AppId)
	if err != nil {
		return nil, err
	}
	owners, err := a.shareOwners(names)
	if err != nil {
		return nil, err
	}
	// Workspace deletes and renames hold the write lock while they check
	// for connections, and the store does not know workspaces, so each is
	// checked here and stays until the share ends. The store checks
	// namespaces.
	a.workspaceWikiMu.RLock()
	defer a.workspaceWikiMu.RUnlock()
	if !a.sharesWithNamespaces() {
		for _, owner := range owners {
			if err := a.requireWorkspaceExists(ctx, owner); err != nil {
				return nil, err
			}
		}
	}
	created, err := a.connectionStore.ShareApp(ctx, app.ID, owners, all)
	if conflict, ok := errors.AsType[*connection.ShareConflictError](err); ok {
		taken := make([]string, len(conflict.Owners))
		for i, owner := range conflict.Owners {
			taken[i] = a.ownerToAPI(owner)
		}
		return nil, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeAlreadyExists,
			Message:    fmt.Sprintf("Connection %q already exists in %s. Remove it there first, or rename the shared key", app.Name, strings.Join(taken, ", ")),
		}
	}
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if errors.Is(err, namespace.ErrLifecycleBusy) {
		return nil, namespaceError(err)
	}
	if err != nil {
		return nil, connectionWriteError("share the shared key", err)
	}
	resp := api.ShareOAuthApp200JSONResponse{Namespaces: make([]string, len(created))}
	for i, conn := range created {
		resp.Namespaces[i] = a.ownerToAPI(conn.Workspace)
	}
	resp.Projects = resp.Namespaces
	details := sharedKeyAuditDetails(app)
	// While namespaces are off, the list holds workspaces under the key that
	// audit readers of earlier releases expect.
	if a.sharesWithNamespaces() {
		details["namespaces"] = resp.Namespaces
	} else {
		details["projects"] = resp.Namespaces
	}
	details["all"] = all
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_share", details)
	return resp, nil
}

// ListOAuthAppShares returns the namespaces that have a connection on the
// shared key, and whether it is shared with all namespaces.
func (a *API) ListOAuthAppShares(ctx context.Context, request api.ListOAuthAppSharesRequestObject) (api.ListOAuthAppSharesResponseObject, error) {
	if err := a.requireOAuthAppWrite(ctx); err != nil {
		return nil, err
	}
	app, err := a.sharedKey(ctx, request.AppId)
	if err != nil {
		return nil, err
	}
	owners, all, err := a.connectionStore.SharedKeyOwners(ctx, app.ID)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if errors.Is(err, namespace.ErrLifecycleBusy) {
		return nil, namespaceError(err)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to list the shares of shared key %q: %w", app.Name, err)
	}
	namespaces := make([]string, 0, len(owners))
	for _, owner := range owners {
		namespaces = append(namespaces, a.ownerToAPI(owner))
	}
	slices.Sort(namespaces)
	return api.ListOAuthAppShares200JSONResponse{All: all, Namespaces: namespaces, Projects: namespaces}, nil
}

// sharedKey returns the shared key with id.
func (a *API) sharedKey(ctx context.Context, id string) (*connection.App, error) {
	app, err := a.connectionStore.GetApp(ctx, id)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, errOAuthAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	if !app.Provider.HoldsModelKey() {
		return nil, badConnectionRequest(fmt.Sprintf("OAuth app %q is no shared key; only a shared key is shared", app.Name))
	}
	return app, nil
}

// shareOwners returns the connection owners that names give, without
// repeats: namespaces while namespaces are on, and otherwise workspaces, global
// for DAGs without a workspace label.
func (a *API) shareOwners(names []string) ([]string, error) {
	owners := make([]string, 0, len(names))
	for _, name := range names {
		owner := strings.TrimSpace(name)
		if !a.sharesWithNamespaces() {
			var err error
			if owner, err = parseConnectionWorkspace(&owner); err != nil {
				return nil, err
			}
		} else if owner == "" {
			return nil, badConnectionRequest("a namespace name is empty")
		}
		if !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
	}
	return owners, nil
}

// ownerToAPI names owner as requests name it: a namespace while namespaces are
// on, and otherwise a workspace, or global.
func (a *API) ownerToAPI(owner string) string {
	if a.sharesWithNamespaces() {
		return owner
	}
	return connectionWorkspaceToAPI(owner)
}

// sharesWithNamespaces reports whether a shared key is shared with namespaces,
// which own the connections while namespaces are on, rather than workspaces.
// The share routes serve no namespace of their own, so the request's namespace
// does not tell.
func (a *API) sharesWithNamespaces() bool {
	return a.config != nil && a.config.NamespacesEnabled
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
