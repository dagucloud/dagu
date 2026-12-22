// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	// globalConnectionWorkspace is how the API names
	// secretpkg.GlobalWorkspace, which holds the connections of DAGs
	// without a workspace label.
	globalConnectionWorkspace = "global"
	brokenConnectionReason    = "The connection's token state is missing or cannot be decoded or decrypted. Remove the connection and add it again."
)

var (
	errConnectionsUnavailable = &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    "Connections need encrypted storage, which is not available",
	}
	errConnectionNotFound = &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    "Connection not found",
	}
	// errTokenStateRead ends the read of storedTokenState without a write.
	errTokenStateRead = errors.New("token state read")
)

func badConnectionRequest(message string) *Error {
	return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: message}
}

// hideConnectionRoutes answers every connection endpoint as the router
// answers a path it does not serve, for use while connections are off.
func hideConnectionRoutes(mountedAPIPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isConnectionPath(r.URL.Path, mountedAPIPath) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isConnectionPath reports whether path, under mountedAPIPath, is that of
// a connection endpoint: its first segment is oauth-apps, connections, or
// model-choices, or starts with connection-, or it is the notification
// connection's.
func isConnectionPath(path, mountedAPIPath string) bool {
	relative, ok := strings.CutPrefix(path, strings.TrimSuffix(mountedAPIPath, "/"))
	if !ok {
		return false
	}
	relative = strings.TrimPrefix(relative, "/")
	if relative == notificationConnectionPath || strings.HasPrefix(relative, notificationConnectionPath+"/") {
		return true
	}
	root, _, _ := strings.Cut(relative, "/")
	return root == "oauth-apps" || root == "connections" || root == "model-choices" || strings.HasPrefix(root, "connection-")
}

// ConnectionsEnabled reports whether the experimental_connections switch
// is on, so callers outside the router can hide connections as it does.
func (a *API) ConnectionsEnabled() bool {
	return a.config != nil && a.config.ConnectionsEnabled
}

// ListConnections lists the connections of one workspace. Those who may
// list tools also see the stored catalog of each mcp connection.
func (a *API) ListConnections(ctx context.Context, request api.ListConnectionsRequestObject) (api.ListConnectionsResponseObject, error) {
	ws, err := a.connectionWorkspace(ctx, request.Params.Workspace, auth.Role.IsSet)
	if err != nil {
		return nil, err
	}
	role, _, err := a.effectiveRoleForWorkspace(ctx, ws)
	if err != nil {
		return nil, err
	}
	listsTools := role.CanWrite() && a.toolCatalog != nil
	conns, err := a.connectionStore.List(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("failed to list connections: %w", err)
	}
	var pg *pagination.Paginator
	if request.Params.Page != nil || request.Params.PerPage != nil {
		paginator := pagination.NewPaginator(valueOf(request.Params.Page), valueOf(request.Params.PerPage))
		pg = &paginator
	}
	total := len(conns)
	if pg != nil {
		// Only the page's token states are read.
		conns = pageOf(conns, *pg)
	}
	resp := api.ListConnections200JSONResponse{Connections: make([]api.Connection, 0, len(conns))}
	if pg != nil {
		page := toPagination(pagination.NewPaginatedResult(conns, total, *pg))
		resp.Pagination = &page
	}
	for _, conn := range conns {
		item, state, err := a.connectionResponseState(ctx, conn)
		if err != nil {
			return nil, err
		}
		if listsTools && conn.Provider == connection.ProviderMCP && state != nil {
			item.Catalog = a.catalogSummary(ctx, conn, state.Generation)
		}
		resp.Connections = append(resp.Connections, item)
	}
	return resp, nil
}

// catalogSummary returns what the list shows of the stored catalog of
// conn, an mcp connection whose credential is of generation, or nil when
// the catalog cannot be read. It sends nothing to the MCP server.
func (a *API) catalogSummary(ctx context.Context, conn *connection.Connection, generation int64) *api.ConnectionCatalogSummary {
	summary, err := a.toolCatalog.Summarize(ctx, conn, generation)
	if err != nil {
		logger.Warn(ctx, "Failed to read the stored tool catalog of a connection", tag.Name(conn.Name), tag.Error(err))
		return nil
	}
	resp := &api.ConnectionCatalogSummary{Error: ptrOf(summary.Error)}
	if summary.Listed {
		// A catalog of no tools still has its count.
		resp.ToolCount = &summary.Tools
		resp.ListedAt = ptrOf(summary.ListedAt)
	}
	return resp
}

// CreateConnection creates a pending connection on an existing app.
func (a *API) CreateConnection(ctx context.Context, request api.CreateConnectionRequestObject) (api.CreateConnectionResponseObject, error) {
	ws, err := a.connectionWorkspace(ctx, request.Params.Workspace, auth.Role.CanManageAudit)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	if connection.Provider(valueOf(body.Provider)).WorkloadIdentity() {
		return a.createIdentity(ctx, ws, body)
	}
	if body.Identity != nil {
		return nil, badConnectionRequest("identity is taken only with provider aws, gcp, azure, vault, or oidc")
	}
	if body.Grant != nil && *body.Grant == api.CreateConnectionRequestGrantStatic {
		return a.createStatic(ctx, ws, body)
	}
	if body.Token != nil || body.Headers != nil {
		return nil, badConnectionRequest("token and headers are taken only with the grant static")
	}
	if body.Provider != nil {
		if *body.Provider == api.CreateConnectionRequestProviderMcp {
			return nil, badConnectionRequest("provider mcp is given only with the grant static; an OAuth mcp connection is created from resource")
		}
		return a.createModel(ctx, ws, body)
	}
	if hasModelFields(body) {
		return nil, badConnectionRequest("preset, protocols, modelsUrl, allowedModels, and key are taken only with provider model")
	}
	grant := connection.GrantAuthorizationCode
	if body.Grant != nil {
		grant = connection.Grant(*body.Grant)
	}
	// A client_credentials token acts as the app itself, which an admin
	// registered, so only an admin decides where it goes.
	if valueOf(body.AllowTokenExport) || grant == connection.GrantClientCredentials {
		if err := a.requireAdmin(ctx); err != nil {
			return nil, err
		}
	}
	var mcp *connect.MCPClient
	if body.Resource != nil {
		// Discovery calls other servers, so it runs before the workspace
		// lock is taken.
		if mcp, err = a.mcpClient(ctx, ws, body, grant); err != nil {
			return nil, err
		}
	}
	created, err := a.createConnection(ctx, ws, body, grant, mcp)
	if err != nil {
		a.discardMCPClient(ctx, mcp)
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_create", connectionAuditDetails(created))
	if created.Grant == connection.GrantClientCredentials {
		// The fetch runs after the workspace lock is released, so a slow
		// token endpoint holds up no other write. A failed fetch leaves the
		// connection pending with its error, which the response shows.
		a.auditTokenFetch(ctx, created, a.connectEngine.Fetch(ctx, created))
	}
	resp, err := a.connectionResponse(ctx, created)
	if err != nil {
		return nil, err
	}
	return api.CreateConnection201JSONResponse(resp), nil
}

// mcpClient returns the client and resource of the mcp connection that
// body asks for in ws: the app it names, or one that discovery picks or
// registers. A client registered for it is audited.
func (a *API) mcpClient(ctx context.Context, ws string, body *api.CreateConnectionRequest, grant connection.Grant) (*connect.MCPClient, error) {
	if grant != connection.GrantAuthorizationCode {
		return nil, badConnectionRequest(fmt.Sprintf("An mcp connection uses the %s grant", connection.GrantAuthorizationCode))
	}
	if body.Client != nil && body.App != nil {
		return nil, badConnectionRequest("client picks the client that discovery finds, so it is not taken with app")
	}
	// A taken or invalid name fails before a client is registered for it.
	key := connection.Key{Workspace: ws, Name: body.Name}
	if err := key.Validate(); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	if _, err := a.connectionStore.Get(ctx, key); err == nil {
		return nil, errConnectionExists(body.Name)
	}
	var configured string
	if a.publicURL != nil {
		configured = a.publicURL()
	}
	client, err := a.connectEngine.MCPClient(ctx, valueOf(body.Resource), connect.MCPClientOptions{
		App:               valueOf(body.App),
		Name:              body.Name,
		PublicURL:         a.usablePublicURL(ctx),
		CallbackURI:       a.localCallback(ctx, connection.ClientTypeWeb),
		ClientMetadataURL: connect.ClientMetadataURL(configured),
		Client:            connection.AppKind(valueOf(body.Client)),
	})
	switch {
	case errors.Is(err, connection.ErrAppNotFound):
		return nil, badConnectionRequest(fmt.Sprintf("OAuth app %q not found", valueOf(body.App)))
	case errors.Is(err, connection.ErrInvalid):
		return nil, badConnectionRequest(err.Error())
	case err != nil:
		return nil, connectError(err)
	}
	if client.Registered {
		a.logAudit(ctx, audit.CategoryConnection, "oauth_app_create", oauthAppAuditDetails(client.App, false))
	}
	return client, nil
}

// discardMCPClient deletes the dcr app registered for a connection that was
// not created, since a dcr app belongs to its connection alone.
func (a *API) discardMCPClient(ctx context.Context, client *connect.MCPClient) {
	if client != nil && client.Registered && client.App.Kind == connection.AppKindDCR {
		a.deleteDCRApp(ctx, client.App)
	}
}

// deleteDCRApp deletes app, a dcr app whose connection is gone. A failure
// leaves the app for an admin to remove.
func (a *API) deleteDCRApp(ctx context.Context, app *connection.App) {
	err := a.connectionStore.DeleteApp(context.WithoutCancel(ctx), app.ID)
	if err != nil && !errors.Is(err, connection.ErrAppNotFound) {
		logger.Warn(ctx, "Failed to delete the OAuth app of a removed mcp connection", tag.Name(app.Name), tag.Error(err))
		return
	}
	a.logAudit(ctx, audit.CategoryConnection, "oauth_app_delete", oauthAppAuditDetails(app, false))
}

func errConnectionExists(name string) *Error {
	return &Error{
		HTTPStatus: http.StatusConflict,
		Code:       api.ErrorCodeAlreadyExists,
		Message:    fmt.Sprintf("Connection %q already exists in this workspace", name),
	}
}

// createConnection stores the connection that body describes in ws, on the
// client of mcp when it is set. Workspace deletes and renames hold the
// write lock while they check for connections, so none runs between the
// workspace check and the create; once created, the connection is what
// they find.
func (a *API) createConnection(ctx context.Context, ws string, body *api.CreateConnectionRequest, grant connection.Grant, mcp *connect.MCPClient) (*connection.Connection, error) {
	a.workspaceWikiMu.RLock()
	defer a.workspaceWikiMu.RUnlock()
	if err := a.requireWorkspaceExists(ctx, ws); err != nil {
		return nil, err
	}
	app, err := a.connectionApp(ctx, body, grant, mcp)
	if err != nil {
		return nil, err
	}
	conn := &connection.Connection{
		Workspace:        ws,
		Name:             body.Name,
		Provider:         app.Provider,
		App:              app.ID,
		Grant:            grant,
		Services:         connectionServices(body.Services),
		Scopes:           valueOf(body.Scopes),
		BoundHosts:       valueOf(body.BoundHosts),
		AllowTokenExport: valueOf(body.AllowTokenExport),
	}
	if mcp != nil {
		conn.Resource = mcp.Resource
		if body.Scopes == nil {
			conn.Scopes = mcp.Scopes
		}
	}
	if err := validateConnectionFields(conn); err != nil {
		return nil, err
	}
	return a.storeConnection(ctx, conn)
}

// storeConnection stores conn, a new connection, refusing a taken name.
func (a *API) storeConnection(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	created, err := a.connectionStore.Create(ctx, conn)
	if errors.Is(err, connection.ErrAlreadyExists) {
		return nil, errConnectionExists(conn.Name)
	}
	if err != nil {
		return nil, connectionWriteError("create connection", err)
	}
	return created, nil
}

// connectionApp returns the app of the connection that body asks for: the
// client of mcp, or the app that body names, which a connection of grant
// must be able to use.
func (a *API) connectionApp(ctx context.Context, body *api.CreateConnectionRequest, grant connection.Grant, mcp *connect.MCPClient) (*connection.App, error) {
	if mcp != nil {
		return mcp.App, nil
	}
	if body.App == nil {
		return nil, badConnectionRequest("app is required, unless resource names an MCP server")
	}
	if body.Client != nil {
		return nil, badConnectionRequest("client is taken only with resource, for an mcp connection")
	}
	app, err := a.connectionStore.GetApp(ctx, *body.App)
	if errors.Is(err, connection.ErrAppNotFound) {
		return nil, badConnectionRequest(fmt.Sprintf("OAuth app %q not found", *body.App))
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read OAuth app: %w", err)
	}
	if app.Provider == connection.ProviderMCP {
		return nil, badConnectionRequest("An mcp connection needs resource, the URL of its MCP server")
	}
	if app.Provider.HoldsModelKey() {
		return nil, errSharedKeyConnection
	}
	if err := connectableApp(app, grant); err != nil {
		return nil, err
	}
	return app, nil
}

// GetConnection returns one connection.
func (a *API) GetConnection(ctx context.Context, request api.GetConnectionRequestObject) (api.GetConnectionResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.IsSet)
	if err != nil {
		return nil, err
	}
	resp, err := a.connectionResponse(ctx, conn)
	if err != nil {
		return nil, err
	}
	return api.GetConnection200JSONResponse(resp), nil
}

// UpdateConnection changes a connection's metadata. It leaves the tokens
// as they are, except that new scopes of a client_credentials connection
// replace its token with one fetched for them. A failed fetch leaves no
// token and does not fail the update.
func (a *API) UpdateConnection(ctx context.Context, request api.UpdateConnectionRequestObject) (api.UpdateConnectionResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanManageAudit)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil {
		return nil, badConnectionRequest("Request body is required")
	}
	if body.Identity != nil && !conn.Provider.WorkloadIdentity() {
		return nil, badConnectionRequest("identity is taken only for an identity connection")
	}
	if conn.Grant == connection.GrantStatic {
		resp, err := a.updateStaticConnection(ctx, conn, body)
		if err != nil {
			return nil, err
		}
		return api.UpdateConnection200JSONResponse(resp), nil
	}
	if body.Resource != nil || body.Token != nil || body.Headers != nil {
		return nil, badConnectionRequest("resource, token, and headers are changed only on a static mcp connection")
	}
	if conn.Provider.HoldsModelKey() {
		resp, err := a.updateModelConnection(ctx, conn, body)
		if err != nil {
			return nil, err
		}
		return api.UpdateConnection200JSONResponse(resp), nil
	}
	if conn.Provider.WorkloadIdentity() {
		resp, err := a.updateIdentityConnection(ctx, conn, body)
		if err != nil {
			return nil, err
		}
		return api.UpdateConnection200JSONResponse(resp), nil
	}
	if body.Protocols != nil || body.ModelsUrl != nil || body.AllowedModels != nil || body.Key != nil {
		return nil, badConnectionRequest("protocols, modelsUrl, allowedModels, and key are taken only for a model connection")
	}
	// Both checks run against the record the update replaces, so a change
	// that lands first, or a connection created again under the name, is
	// not judged by a stale copy.
	var rescoped bool
	updated, err := a.connectionStore.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		if c.ID != conn.ID {
			return connection.ErrNotFound
		}
		rescoped = c.Grant == connection.GrantClientCredentials && body.Scopes != nil && !slices.Equal(c.Scopes, *body.Scopes)
		requested := c.RequestedScopes()
		if body.AllowTokenExport != nil && *body.AllowTokenExport != c.AllowTokenExport {
			if err := a.requireAdmin(ctx); err != nil {
				return err
			}
		}
		if body.Services != nil {
			c.Services = connectionServices(*body.Services)
		}
		if c.Grant == connection.GrantClientCredentials && (body.Scopes != nil || body.BoundHosts != nil) {
			if err := a.requireAdmin(ctx); err != nil {
				return err
			}
		}
		if body.Scopes != nil {
			c.Scopes = *body.Scopes
		}
		if body.BoundHosts != nil {
			c.BoundHosts = *body.BoundHosts
		}
		if body.AllowTokenExport != nil {
			c.AllowTokenExport = *body.AllowTokenExport
		}
		// A connection that Dagu Cloud holds asks for the scopes of its
		// services' access, and a token asked for other scopes no longer
		// serves it. Dagu Cloud grants them on the server's license, so
		// only an admin changes them, as with a client credentials app.
		if c.Provider.CloudHeld() && !slices.Equal(requested, c.RequestedScopes()) {
			if err := a.requireAdmin(ctx); err != nil {
				return err
			}
		}
		return validateConnectionFields(c)
	})
	if errors.Is(err, connection.ErrNotFound) {
		return nil, errConnectionNotFound
	}
	if err != nil {
		return nil, connectionWriteError("update connection", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_update", connectionAuditDetails(updated))
	if rescoped {
		// The stored token was granted for the old scopes. A failed fetch
		// leaves none, so the next token request fetches again. The new
		// scopes are already stored, so the rescope outlives a client that
		// goes away while it waits for the lock.
		a.auditTokenFetch(ctx, updated, a.connectEngine.Rescope(context.WithoutCancel(ctx), updated))
	}
	resp, err := a.connectionResponse(ctx, updated)
	if err != nil {
		return nil, err
	}
	return api.UpdateConnection200JSONResponse(resp), nil
}

// FetchConnectionToken reconnects a client_credentials connection: it
// fetches a new token with the client's credentials.
func (a *API) FetchConnectionToken(ctx context.Context, request api.FetchConnectionTokenRequestObject) (api.FetchConnectionTokenResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanManageAudit)
	if err != nil {
		return nil, err
	}
	resp, err := a.fetchToken(ctx, conn)
	if err != nil {
		return nil, err
	}
	return api.FetchConnectionToken200JSONResponse(resp), nil
}

// fetchToken fetches a new token of the client_credentials connection conn
// with the client's credentials.
func (a *API) fetchToken(ctx context.Context, conn *connection.Connection) (api.Connection, error) {
	if err := requireSignIn(conn); err != nil {
		return api.Connection{}, err
	}
	if conn.Grant != connection.GrantClientCredentials {
		return api.Connection{}, badConnectionRequest(fmt.Sprintf("Connection %q uses the %s grant, whose reconnect signs in through /authorization", conn.Name, conn.Grant))
	}
	err := a.connectEngine.Fetch(ctx, conn)
	a.auditTokenFetch(ctx, conn, err)
	if err != nil {
		return api.Connection{}, connectError(err)
	}
	return a.connectionResponse(ctx, conn)
}

// auditTokenFetch records the outcome of a token fetch of conn, with the
// provider's error when it failed. The entry holds no token.
func (a *API) auditTokenFetch(ctx context.Context, conn *connection.Connection, fetchErr error) {
	details := connectionAuditKey(conn)
	details["fetched"] = fetchErr == nil
	if fetchErr != nil {
		details["reason"] = fetchErr.Error()
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_token_fetch", details)
}

// DeleteConnection removes a connection and revokes its refresh token as
// the connect engine decides.
func (a *API) DeleteConnection(ctx context.Context, request api.DeleteConnectionRequestObject) (api.DeleteConnectionResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanManageAudit)
	if err != nil {
		return nil, err
	}
	if err := a.removeConnection(ctx, conn); err != nil {
		return nil, err
	}
	return api.DeleteConnection204Response{}, nil
}

// removeConnection removes conn, with a dcr app that belongs to it alone.
func (a *API) removeConnection(ctx context.Context, conn *connection.Connection) error {
	err := a.connectEngine.Remove(ctx, conn)
	if errors.Is(err, connection.ErrNotFound) {
		return errConnectionNotFound
	}
	if err != nil {
		return fmt.Errorf("failed to remove connection: %w", err)
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_delete", connectionAuditDetails(conn))
	if app, err := a.connectionStore.GetApp(ctx, conn.App); err == nil && app.Kind == connection.AppKindDCR {
		a.deleteDCRApp(ctx, app)
	}
	return nil
}

// AuditRevocation writes the outcome of a refresh token revocation, which
// the connect engine reports, to the audit log. The entry holds no token.
func (a *API) AuditRevocation(ctx context.Context, r connect.Revocation) {
	details := map[string]any{
		"workspace": connectionWorkspaceToAPI(r.Connection.Workspace),
		"name":      r.Connection.Name,
		"id":        r.ConnectionID,
		"app":       r.App,
		"token":     string(r.Token),
		"revoked":   r.Reason == "",
	}
	if r.Reason != "" {
		details["reason"] = r.Reason
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_token_revoke", details)
}

// requireNoConnections refuses to delete or rename workspaceName while it
// owns connections. Either would orphan them, and a workspace created later
// under the old name would inherit them.
func (a *API) requireNoConnections(ctx context.Context, workspaceName string) error {
	// While namespaces are on, a workspace owns no connection.
	if a.connectionNamespace() != "" {
		return nil
	}
	store := a.connectionStore
	if store == nil && a.storedConnections != nil {
		var err error
		if store, err = a.storedConnections(); err != nil {
			return fmt.Errorf("failed to open the stored connections: %w", err)
		}
	}
	if store == nil {
		return nil
	}
	conns, err := store.List(ctx, workspaceName)
	if err != nil {
		return fmt.Errorf("failed to list the workspace's connections: %w", err)
	}
	if len(conns) == 0 {
		return nil
	}
	names := make([]string, len(conns))
	for i, conn := range conns {
		names[i] = conn.Name
	}
	return &Error{
		HTTPStatus: http.StatusConflict,
		Code:       api.ErrorCodeConflict,
		Message:    fmt.Sprintf("Workspace %q owns connections %s. Remove them first", workspaceName, strings.Join(names, ", ")),
	}
}

// requireWorkspaceExists refuses a connection in a workspace that does not
// exist, which a workspace created later under that name would inherit.
func (a *API) requireWorkspaceExists(ctx context.Context, workspaceName string) error {
	if workspaceName == secretpkg.GlobalWorkspace || a.workspaceStore == nil || a.connectionNamespace() != "" {
		return nil
	}
	_, err := a.workspaceStore.GetByName(ctx, workspaceName)
	if errors.Is(err, workspace.ErrWorkspaceNotFound) {
		return &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("Workspace %q not found", workspaceName),
		}
	}
	if err != nil {
		return fmt.Errorf("failed to read workspace: %w", err)
	}
	return nil
}

// connectionWorkspace returns the owner of the connections that raw names,
// once the caller is found to have a role there that allowed accepts: the
// workspace raw names, or, while namespaces are on, the namespace the API
// serves, whose connections take no workspace. A caller without access to
// the owner finds no connection.
func (a *API) connectionWorkspace(ctx context.Context, raw *string, allowed func(auth.Role) bool) (string, error) {
	if a.connectionStore == nil || a.connectEngine == nil {
		return "", errConnectionsUnavailable
	}
	return a.connectionOwner(ctx, raw, allowed)
}

// connectionOwner returns what connectionWorkspace does, also while
// connections are off, for a caller that reads none.
func (a *API) connectionOwner(ctx context.Context, raw *string, allowed func(auth.Role) bool) (string, error) {
	ws, err := parseConnectionWorkspace(raw)
	if err != nil {
		return "", err
	}
	if namespace := a.connectionNamespace(); namespace != "" {
		if ws != secretpkg.GlobalWorkspace {
			return "", badConnectionRequest("a namespace's connection takes no workspace")
		}
		ws = namespace
	}
	role, ok, err := a.effectiveRoleForWorkspace(ctx, ws)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errConnectionNotFound
	}
	if !allowed(role) {
		return "", errInsufficientPermissions
	}
	return ws, nil
}

func (a *API) getConnection(ctx context.Context, name string, rawWorkspace *string, allowed func(auth.Role) bool) (*connection.Connection, error) {
	ws, err := a.connectionWorkspace(ctx, rawWorkspace, allowed)
	if err != nil {
		return nil, err
	}
	conn, err := a.connectionStore.Get(ctx, connection.Key{Workspace: ws, Name: name})
	if errors.Is(err, connection.ErrNotFound) {
		return nil, errConnectionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read connection: %w", err)
	}
	return conn, nil
}

// connectionResponse reads conn's token state and returns what the API
// shows of conn, which holds no secret.
func (a *API) connectionResponse(ctx context.Context, conn *connection.Connection) (api.Connection, error) {
	resp, _, err := a.connectionResponseState(ctx, conn)
	return resp, err
}

// connectionResponseState is connectionResponse that also returns the
// token state it read, or nil when the connection shows as broken.
func (a *API) connectionResponseState(ctx context.Context, conn *connection.Connection) (api.Connection, *connection.TokenState, error) {
	state, err := storedTokenState(ctx, a.connectionStore, conn)
	if err != nil {
		return api.Connection{}, nil, fmt.Errorf("connection %q: failed to read token state: %w", conn.Name, err)
	}
	if incompleteStatic(conn, state) {
		state = nil
	}
	resp := toConnectionResponse(conn, state)
	if conn.Workspace != "" && conn.Workspace == a.connectionNamespace() {
		resp.Workspace = globalConnectionWorkspace
	}
	a.setIdentityClaims(ctx, &resp, conn)
	return resp, state, nil
}

// connectionNamespace returns the namespace whose connections the API serves
// while namespaces are on, or "" while they are off, when workspaces own
// connections.
func (a *API) connectionNamespace() string {
	return a.dagRunMgr.Namespace()
}

// storedTokenState returns conn's own token state, or nil when it has none:
// the state is missing, cannot be decoded or decrypted, or belongs to an
// earlier connection with the same key, as after a create that stopped
// halfway. Any other read failure is returned. The store's TokenState reads
// such a state as pending, so this reads it through UpdateTokenState, whose
// function copies it and writes nothing. An identity connection has no
// state to lose, so its fixed one is returned.
func storedTokenState(ctx context.Context, store connection.Store, conn *connection.Connection) (*connection.TokenState, error) {
	if conn.Provider.WorkloadIdentity() {
		return store.TokenState(ctx, conn)
	}
	var state connection.TokenState
	_, err := store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		state = *st
		return errTokenStateRead
	})
	switch {
	case errors.Is(err, errTokenStateRead):
		return &state, nil
	case errors.Is(err, connection.ErrNotFound), errors.Is(err, connection.ErrCorrupt):
		return nil, nil
	default:
		return nil, err
	}
}

// toConnectionResponse returns conn as the API shows it, with its status
// from state. A nil state shows the connection as broken.
func toConnectionResponse(conn *connection.Connection, state *connection.TokenState) api.Connection {
	resp := api.Connection{
		Name:             conn.Name,
		Workspace:        connectionWorkspaceToAPI(conn.Workspace),
		Provider:         api.ConnectionProviderName(conn.Provider),
		App:              conn.App,
		Grant:            api.ConnectionGrant(conn.Grant),
		Services:         make([]api.ConnectionService, len(conn.Services)),
		Scopes:           nonNil(conn.Scopes),
		BoundHosts:       nonNil(conn.BoundHosts),
		Resource:         ptrOf(conn.Resource),
		Identity:         toConnectionIdentity(conn.Identity),
		AllowTokenExport: conn.AllowTokenExport,
		Status:           api.ConnectionStatusBroken,
		StatusReason:     ptrOf(brokenConnectionReason),
		GrantedScopes:    []string{},
		CreatedAt:        conn.CreatedAt,
		UpdatedAt:        conn.UpdatedAt,
	}
	for i, svc := range conn.Services {
		resp.Services[i] = api.ConnectionService{Name: svc.Name, Access: api.ConnectionAccess(svc.Access), MissingScopes: []string{}}
	}
	setModelFields(&resp, conn, state)
	setStaticFields(&resp, conn, state)
	if state == nil {
		return resp
	}
	resp.Status = api.ConnectionStatus(state.Status)
	resp.StatusReason = ptrOf(state.StatusReason)
	resp.Account = ptrOf(state.Account)
	resp.GrantedScopes = nonNil(state.GrantedScopes)
	resp.RefreshTokenConfigured = state.RefreshToken != ""
	resp.RefreshTokenExpiresAt = ptrOf(state.RefreshTokenExpiresAt)
	resp.RefreshedAt = ptrOf(state.RefreshedAt)
	resp.Generation = ptrOf(state.Generation)
	// A connection that never connected has no grant to lack scopes in.
	// Dagu Cloud grants a connection it holds the access of its GitHub
	// App, which reports write without read and which no reconnect in
	// Dagu changes, so Dagu Cloud's refusal of a token says what is
	// missing instead.
	if state.Status != connection.TokenStatusPending && !conn.Provider.CloudHeld() {
		for i, svc := range conn.Services {
			resp.Services[i].MissingScopes = nonNil(conn.MissingScopes(svc, state.GrantedScopes))
		}
	}
	// A rejected shared key stands for the status of each connection on it.
	if sharedKeyRejected(conn) {
		shared := conn.Model.SharedKey
		resp.Status = api.ConnectionStatusNeedsReconnect
		resp.StatusReason = new(fmt.Sprintf("shared key %q: %s", shared.Name, shared.StatusReason))
	}
	return resp
}

// parseConnectionWorkspace returns the workspace that raw names. Runs find
// a connection by their DAG's workspace label, which is lowercased, so a
// workspace name with an uppercase letter is refused: no run could use its
// connections.
func parseConnectionWorkspace(raw *string) (string, error) {
	name := strings.TrimSpace(valueOf(raw))
	if name == "" || name == globalConnectionWorkspace {
		return secretpkg.GlobalWorkspace, nil
	}
	if err := workspace.ValidateName(name); err != nil {
		return "", badConnectionRequest(err.Error())
	}
	if name != strings.ToLower(name) {
		return "", badConnectionRequest(fmt.Sprintf("workspace %q has uppercase letters: DAG workspace labels are lowercased, so no run could use its connections", name))
	}
	return name, nil
}

func connectionWorkspaceToAPI(name string) string {
	if name == secretpkg.GlobalWorkspace {
		return globalConnectionWorkspace
	}
	return name
}

// connectableApp refuses an app that a new connection of grant cannot use.
func connectableApp(app *connection.App, grant connection.Grant) error {
	if app.Kind == connection.AppKindDCR {
		return badConnectionRequest(fmt.Sprintf("OAuth app %q belongs to the connection that registered it", app.Name))
	}
	switch grant {
	case connection.GrantAuthorizationCode:
		if app.ClientType != connection.ClientTypeWeb && app.ClientType != connection.ClientTypeDesktop {
			return badConnectionRequest(fmt.Sprintf("OAuth app %q has a %s client, which the authorization code grant cannot use", app.Name, app.ClientType))
		}
		if app.Provider == connection.ProviderOAuth2 && (app.Endpoints == nil || app.Endpoints.Authorize == "") {
			return badConnectionRequest(fmt.Sprintf("OAuth app %q names no authorizeUrl, which the authorization code grant needs", app.Name))
		}
	case connection.GrantClientCredentials:
		if app.Provider != connection.ProviderOAuth2 {
			return badConnectionRequest(fmt.Sprintf("The %s grant is taken only for oauth2 apps", grant))
		}
		if app.ClientSecret == "" {
			return badConnectionRequest(fmt.Sprintf("OAuth app %q has no client secret, which the %s grant needs", app.Name, grant))
		}
	case connection.GrantDeviceCode:
		if app.Provider != connection.ProviderOAuth2 {
			return badConnectionRequest(fmt.Sprintf("The %s grant is taken only for oauth2 apps", grant))
		}
		if app.ClientType != connection.ClientTypePublic {
			return badConnectionRequest(fmt.Sprintf("OAuth app %q has a %s client, but the %s grant needs a public client", app.Name, app.ClientType, grant))
		}
		if app.Endpoints == nil || app.Endpoints.Device == "" {
			return badConnectionRequest(fmt.Sprintf("OAuth app %q names no deviceUrl, which the %s grant needs", app.Name, grant))
		}
	case connection.GrantAPIKey, connection.GrantNone:
		return badConnectionRequest(fmt.Sprintf("The %s grant is only for a model connection, which takes provider model and no app", grant))
	case connection.GrantStatic:
		return badConnectionRequest(fmt.Sprintf("The %s grant is only for an mcp connection, which takes resource and no app", grant))
	case connection.GrantWorkloadIdentity:
		return badConnectionRequest(fmt.Sprintf("The %s grant is only for an identity connection, which takes provider aws, gcp, azure, vault, or oidc and no app", grant))
	default:
		return badConnectionRequest(fmt.Sprintf("Unknown grant %q", grant))
	}
	return nil
}

// validateConnectionFields checks the fields a request sets beyond what the
// store validates: each service is a preset of the provider, each scope is
// one word, each bound host is a hostname or host:port, an oauth2
// connection, which no preset serves, names scopes and bound hosts, and an
// mcp connection has no service.
func validateConnectionFields(conn *connection.Connection) error {
	// An mcp connection's token is issued for its MCP server alone.
	if conn.Provider == connection.ProviderMCP && (len(conn.Services) > 0 || len(conn.BoundHosts) > 0) {
		return badConnectionRequest("An mcp connection has no services or bound hosts: its token goes only to its MCP server")
	}
	if conn.Provider == connection.ProviderOAuth2 {
		switch {
		case len(conn.Services) > 0:
			return badConnectionRequest("An oauth2 connection has no services; name its scopes and bound hosts")
		case len(conn.Scopes) == 0:
			return badConnectionRequest("An oauth2 connection needs scopes")
		case len(conn.BoundHosts) == 0:
			return badConnectionRequest("An oauth2 connection needs bound hosts, the hosts that may receive its token")
		}
	}
	for _, scope := range conn.Scopes {
		if !validScope(scope) {
			return badConnectionRequest(fmt.Sprintf("scope %q must be one word of printable ASCII, without quotes or backslashes (RFC 6749, section 3.3)", scope))
		}
	}
	for _, svc := range conn.Services {
		if _, ok := connection.LookupPreset(conn.Provider, svc.Name); !ok {
			return badConnectionRequest(fmt.Sprintf("service %q is not a %s service", svc.Name, conn.Provider))
		}
	}
	for _, host := range conn.BoundHosts {
		if !validBoundHost(host) {
			return badConnectionRequest(fmt.Sprintf("bound host %q must be a hostname or host:port, without a scheme, path, or wildcard", host))
		}
	}
	return nil
}

// validScope reports whether s is a scope token of RFC 6749, section 3.3:
// one or more of %x21, %x23-5B, and %x5D-7E.
func validScope(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x21 || r > 0x7e || r == '"' || r == '\\'
	})
}

// validBoundHost reports whether entry is a hostname or host:port, with no
// scheme, user, path, or wildcard.
func validBoundHost(entry string) bool {
	u, err := url.Parse("https://" + entry)
	return err == nil && u.Host == entry && u.Hostname() != "" &&
		!strings.HasSuffix(entry, ":") && !strings.Contains(entry, "*")
}

func connectionServices(services []api.ConnectionServiceRequest) []connection.Service {
	out := make([]connection.Service, len(services))
	for i, svc := range services {
		out[i] = connection.Service{Name: svc.Name, Access: connection.Access(svc.Access)}
	}
	return out
}

// connectionWriteError maps a store error of a write to a bad request when
// the record is invalid or reserved, and passes on an API error that the
// update function returned.
func connectionWriteError(action string, err error) error {
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return apiErr
	}
	if errors.Is(err, connection.ErrInvalid) || errors.Is(err, connection.ErrReserved) {
		return badConnectionRequest(err.Error())
	}
	return fmt.Errorf("failed to %s: %w", action, err)
}

func connectionAuditDetails(conn *connection.Connection) map[string]any {
	services := make([]string, len(conn.Services))
	for i, svc := range conn.Services {
		services[i] = svc.Name + ":" + string(svc.Access)
	}
	details := map[string]any{
		"workspace":          connectionWorkspaceToAPI(conn.Workspace),
		"name":               conn.Name,
		"id":                 conn.ID,
		"provider":           string(conn.Provider),
		"app":                conn.App,
		"grant":              string(conn.Grant),
		"services":           services,
		"scopes":             nonNil(conn.Scopes),
		"bound_hosts":        nonNil(conn.BoundHosts),
		"resource":           conn.Resource,
		"allow_token_export": conn.AllowTokenExport,
	}
	if m := conn.Model; m != nil {
		details["preset"] = m.Preset
		details["origins"] = modelOrigins(conn)
		details["allowed_models"] = nonNil(m.AllowedModels)
	}
	if conn.Identity != nil {
		details["identity"] = toConnectionIdentity(conn.Identity)
	}
	return details
}
