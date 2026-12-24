// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
)

// errNotListedYet reports a service whose tools no listing has saved, such
// as one whose sign-in has not finished.
var errNotListedYet = errors.New("the tools were not listed yet; the connection page and dagu connection tools list them")

// ListConnectionProviders lists every provider, marking those the server
// connects, and the redirect modes it offers.
func (a *API) ListConnectionProviders(ctx context.Context, _ api.ListConnectionProvidersRequestObject) (api.ListConnectionProvidersResponseObject, error) {
	if a.connectionStore == nil || a.connectEngine == nil {
		return nil, errConnectionsUnavailable
	}
	publicURL := a.usablePublicURL(ctx)
	resp := api.ListConnectionProviders200JSONResponse{PublicUrl: ptrOf(publicURL), AppCallbacks: ptrOf(a.appCallbacks(ctx))}
	for _, offer := range connect.Offers(publicURL) {
		resp.Redirects = append(resp.Redirects, api.ConnectionRedirect{
			Mode:        api.ConnectionRedirectMode(offer.Mode),
			ClientType:  api.OAuthClientType(offer.ClientType),
			RedirectUri: ptrOf(offer.URI),
		})
	}
	available := a.connectEngine.Providers()
	resp.Providers = []api.ConnectionProvider{}
	for _, provider := range connection.Providers() {
		if provider.WorkloadIdentity() && !a.workloadIdentityEnabled() {
			continue
		}
		p := toConnectionProvider(provider, a.connectEngine.Guide(provider))
		// A model connection holds a key, and an identity connection its
		// settings. Neither signs anyone in, so every server with
		// connections creates one.
		p.Available = new(provider.HoldsModelKey() || provider.WorkloadIdentity() || slices.Contains(available, provider))
		resp.Providers = append(resp.Providers, p)
	}
	return resp, nil
}

// ListConnectionTemplates lists the starter DAGs, each naming the requested
// connection.
func (a *API) ListConnectionTemplates(_ context.Context, request api.ListConnectionTemplatesRequestObject) (api.ListConnectionTemplatesResponseObject, error) {
	templates := connection.Templates()
	resp := api.ListConnectionTemplates200JSONResponse{Templates: make([]api.ConnectionTemplate, 0, len(templates))}
	for _, tmpl := range templates {
		spec, err := tmpl.Spec(request.Params.Connection)
		if err != nil {
			return nil, badConnectionRequest(err.Error())
		}
		resp.Templates = append(resp.Templates, api.ConnectionTemplate{Id: tmpl.ID, Description: tmpl.Description, Spec: spec})
	}
	return resp, nil
}

// StoredConnectionTools returns the tools that each MCP service of the
// named connection listed when its catalog was last saved, without
// listing any server. A service without a saved catalog has an error and
// no tools. It needs developer or above in the connection's workspace.
func (a *API) StoredConnectionTools(ctx context.Context, name string, workspace *string) ([]api.ConnectionToolServer, error) {
	if a.connectionStore == nil || a.toolCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	conn, err := a.getConnection(ctx, name, workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	servers := mcpServers(conn)
	resp := make([]api.ConnectionToolServer, len(servers))
	for i, server := range servers {
		catalog, err := a.toolCatalog.Stored(ctx, conn, server)
		if errors.Is(err, connection.ErrCatalogNotFound) {
			err = errNotListedYet
		}
		resp[i] = toConnectionToolServer(server, catalog, err)
	}
	return resp, nil
}

// TestConnection probes each of a connection's services with its live
// token, or a static mcp connection's server with its stored credential. A
// model connection reads its models instead. An identity connection is refused,
// since TestIdentity tests it.
func (a *API) TestConnection(ctx context.Context, request api.TestConnectionRequestObject) (api.TestConnectionResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	if conn.Provider.HoldsModelKey() {
		return a.testModelConnection(ctx, conn)
	}
	if conn.Provider.WorkloadIdentity() {
		return nil, badConnectionRequest(fmt.Sprintf(
			"Connection %q is an identity connection. Test it for a DAG with 'dagu identity test <dag> --identity %s'", conn.Name, conn.Name))
	}
	probes, err := a.connectEngine.Test(ctx, conn)
	if err != nil {
		return nil, connectError(err)
	}
	return api.TestConnection200JSONResponse{Services: toConnectionProbes(probes)}, nil
}

// ListConnectionTools reads the tool catalog of each MCP service of a
// connection, or of the one that the request names.
func (a *API) ListConnectionTools(ctx context.Context, request api.ListConnectionToolsRequestObject) (api.ListConnectionToolsResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	if a.toolCatalog == nil {
		return nil, errConnectionsUnavailable
	}
	servers := mcpServers(conn)
	if request.Params.Server != nil {
		servers = []string{*request.Params.Server}
	}
	resp := api.ListConnectionTools200JSONResponse{Servers: make([]api.ConnectionToolServer, len(servers))}
	errs := make([]error, len(servers))
	// Each stale catalog lists its server, so the servers list together.
	var wg sync.WaitGroup
	for i, server := range servers {
		wg.Go(func() {
			catalog, err := a.toolCatalog.Catalog(ctx, conn, server)
			resp.Servers[i], errs[i] = toConnectionToolServer(server, catalog, err), err
		})
	}
	wg.Wait()
	if request.Params.Server != nil && errors.Is(errs[0], toolcatalog.ErrNotMCPService) {
		return nil, badConnectionRequest(errs[0].Error())
	}
	return resp, nil
}

// mcpServers returns the catalogs that conn's tools come from: each
// service with an MCP server, or the server of an mcp connection.
func mcpServers(conn *connection.Connection) []string {
	if conn.Provider == connection.ProviderMCP {
		return []string{""}
	}
	servers := []string{}
	for _, svc := range conn.Services {
		if p, ok := connection.LookupPreset(conn.Provider, svc.Name); ok && p.MCPURL != "" {
			servers = append(servers, svc.Name)
		}
	}
	return servers
}

func toConnectionProvider(provider connection.Provider, guide connect.Guide) api.ConnectionProvider {
	resp := api.ConnectionProvider{
		Name:       api.ConnectionProviderName(provider),
		UserScopes: nonNil(connection.UserScopes(provider)),
		Services:   []api.ConnectionPreset{},
	}
	if guide != nil {
		links := guide.SetupLinks()
		resp.SetupLinks = &api.ConnectionProviderSetupLinks{
			Clients:       ptrOf(links.Clients),
			ConsentScreen: ptrOf(links.ConsentScreen),
			AdminTrust:    ptrOf(links.AdminTrust),
		}
	}
	for _, p := range connection.Presets(provider) {
		preset := api.ConnectionPreset{
			Name:        p.Name,
			McpUrl:      ptrOf(p.MCPURL),
			ReadScopes:  nonNil(p.ReadScopes),
			WriteScopes: nonNil(p.WriteScopes),
			Apis:        []string{},
			Preview:     p.Preview,
		}
		if guide != nil {
			preset.Apis = nonNil(guide.ServiceAPIs(p.Name))
			preset.EnableApisUrl = ptrOf(guide.EnableAPIsLink(preset.Apis))
		}
		resp.Services = append(resp.Services, preset)
	}
	if provider.HoldsModelKey() {
		resp.ModelPresets = new(toModelPresets(connection.ModelPresets()))
	}
	if provider.WorkloadIdentity() {
		resp.IdentityFields = new(toIdentityFields(provider))
	}
	return resp
}

func toModelPresets(presets []connection.ModelPreset) []api.ModelPreset {
	resp := make([]api.ModelPreset, len(presets))
	for i, p := range presets {
		protocols := make([]api.ModelPresetProtocol, len(p.Protocols))
		for j, row := range p.Protocols {
			protocols[j] = api.ModelPresetProtocol{
				Protocol:     api.ModelProtocolName(row.Protocol),
				BaseUrl:      ptrOf(row.BaseURL),
				Auth:         ptrOf(api.ModelAuth(row.Auth)),
				HasModelsUrl: row.HasModelsURL,
			}
		}
		resp[i] = api.ModelPreset{Name: p.Name, Local: p.Local, Protocols: protocols}
	}
	return resp
}

func toConnectionToolServer(server string, catalog *connection.Catalog, err error) api.ConnectionToolServer {
	resp := api.ConnectionToolServer{Server: server, Tools: []api.ConnectionTool{}}
	if err != nil {
		resp.Error = ptrOf(err.Error())
		return resp
	}
	resp.ListedAt = ptrOf(catalog.ListedAt)
	for _, tool := range catalog.Tools {
		item := api.ConnectionTool{
			Name:        tool.Name,
			Description: ptrOf(tool.Description),
			InputSchema: jsonObject(tool.InputSchema),
		}
		if annotations := jsonObject(tool.Annotations); len(annotations) > 0 {
			item.Annotations = &annotations
		}
		resp.Tools = append(resp.Tools, item)
	}
	return resp
}

// jsonObject decodes raw as a JSON object, or returns an empty one when it
// holds none. Numbers keep their literal, so a schema's large integer
// bounds survive.
func jsonObject(raw json.RawMessage) map[string]any {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return map[string]any{}
	}
	return obj
}
