// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// ClientMetadataPath is the path, under the server's public URL, of its
// Client ID Metadata Document, whose URL is the client ID of its cimd apps.
const ClientMetadataPath = "/oauth/client-metadata.json"

// clientName is how the Client ID Metadata Document and dynamic client
// registrations name Dagu to the person who consents.
const clientName = "Dagu"

// ErrDiscoveryFailed reports an MCP server, or its authorization server,
// whose metadata Dagu could not read or accept, or that refused to
// register a client. The error's text says why, without secrets.
var ErrDiscoveryFailed = errors.New("MCP server authorization discovery failed")

// Discovery is what an MCP server and its authorization server publish
// about signing in to the MCP server. It holds no secret.
type Discovery struct {
	// Resource is the canonical URL of the MCP server.
	Resource string
	// Internal reports that every address of the MCP server's host was
	// internal when discovery resolved it, so registration may reach
	// internal addresses too.
	Internal bool
	// Endpoints are the authorization server's authorize, token, and
	// revoke URLs, and its issuer, which its metadata matched.
	Endpoints connection.Endpoints
	// RegistrationURL is the dynamic client registration endpoint (RFC
	// 7591), or empty when the authorization server has none.
	RegistrationURL string
	// ClientMetadataDocuments reports that the authorization server takes
	// a Client ID Metadata Document's URL as a client ID.
	ClientMetadataDocuments bool
	// TokenAuthMethods are the token endpoint auth methods that the
	// authorization server takes, as RFC 8414 names them.
	TokenAuthMethods []string
	// Scopes are the scopes to ask for: those the MCP server's challenge
	// names, else those its protected resource metadata lists, with
	// offline_access when the authorization server offers it.
	Scopes []string
}

// Registrar is a Provider that finds the authorization server of an MCP
// server and registers clients with it.
type Registrar interface {
	// Discover reads the authorization metadata of the MCP server whose
	// canonical URL is resource. It fails with ErrDiscoveryFailed.
	Discover(ctx context.Context, resource string) (*Discovery, error)
	// Register registers a client for redirect with d's authorization
	// server, through dynamic client registration, and returns it as an
	// app of kind dcr without an ID or name. It fails with
	// ErrDiscoveryFailed.
	Register(ctx context.Context, d *Discovery, redirect Redirect) (*connection.App, error)
}

// MCPClientOptions are what decides the client of a new mcp connection.
type MCPClientOptions struct {
	// App is the ID of an mcp app that a user registered, or empty for the
	// engine to pick or register a client.
	App string
	// Name names a client that the engine registers for the connection.
	Name string
	// PublicURL is the server's usable public URL, or empty.
	PublicURL string
	// CallbackURI is the localhost callback that a web client registered
	// at PublicURL records, or empty.
	CallbackURI string
	// ClientMetadataURL is the URL of the server's Client ID Metadata
	// Document, or empty when the server has no public HTTPS URL.
	ClientMetadataURL string
	// Client is the kind of client to use, AppKindCIMD or AppKindDCR, or
	// empty to pick one in the MCP authorization spec's order. A dcr client
	// serves a server whose public URL the authorization server cannot
	// reach.
	Client connection.AppKind
}

// MCPClient is the client and resource of a new mcp connection.
type MCPClient struct {
	App *connection.App
	// Resource is the canonical URL of the MCP server.
	Resource string
	// Scopes are the scopes that discovery found, or none for an app that
	// a user registered.
	Scopes []string
	// Registered reports that the engine created App for this connection:
	// a dcr app, which the connection owns, or the first cimd app of the
	// authorization server.
	Registered bool
}

// MCPClient returns the client that a new mcp connection to the MCP server
// at resource uses, in the order of the MCP authorization spec: the app
// that opts names; else, after discovery, the cimd app of the server's
// authorization server, created on first use, when the authorization
// server takes Client ID Metadata Documents and opts has the document's
// URL; else a dcr app registered for the connection alone. opts.Client
// picks one of the two instead. An authorization server that takes none
// that may be picked fails with ErrUnsupported, whose text says what client
// to register. An invalid resource fails with connection.ErrInvalid.
func (e *Engine) MCPClient(ctx context.Context, resource string, opts MCPClientOptions) (*MCPClient, error) {
	canonical, err := connection.CanonicalResource(resource)
	if err != nil {
		return nil, err
	}
	if opts.Client != "" && opts.Client != connection.AppKindCIMD && opts.Client != connection.AppKindDCR {
		return nil, fmt.Errorf("%w: client %q must be %s or %s", connection.ErrInvalid, opts.Client, connection.AppKindCIMD, connection.AppKindDCR)
	}
	if opts.App != "" {
		app, err := e.store.GetApp(ctx, opts.App)
		if err != nil {
			return nil, err
		}
		if app.Provider != connection.ProviderMCP || app.Kind != connection.AppKindBYO {
			return nil, fmt.Errorf("%w: OAuth app %q is not an %s app that a user registered", connection.ErrInvalid, app.Name, connection.ProviderMCP)
		}
		if app.ClientType != connection.ClientTypeWeb && app.ClientType != connection.ClientTypeDesktop {
			return nil, fmt.Errorf("%w: OAuth app %q has a %s client, which the authorization code grant cannot use", connection.ErrInvalid, app.Name, app.ClientType)
		}
		return &MCPClient{App: app, Resource: canonical}, nil
	}
	registrar, ok := e.providers[connection.ProviderMCP].(Registrar)
	if !ok {
		return nil, fmt.Errorf("%w: provider %q", ErrUnsupported, connection.ProviderMCP)
	}
	d, err := registrar.Discover(ctx, canonical)
	if err != nil {
		return nil, err
	}
	client := &MCPClient{Resource: canonical, Scopes: d.Scopes}
	cimd := d.ClientMetadataDocuments && opts.ClientMetadataURL != "" && opts.Client != connection.AppKindDCR
	dcr := d.RegistrationURL != "" && opts.Client != connection.AppKindCIMD
	switch {
	case cimd:
		client.App, client.Registered, err = e.cimdApp(ctx, d, opts.ClientMetadataURL)
	case dcr:
		client.App, err = e.dcrApp(ctx, registrar, d, opts)
		client.Registered = err == nil
	default:
		return nil, noMCPClient(d, opts)
	}
	if err != nil {
		return nil, err
	}
	return client, nil
}

// cimdApp returns the cimd app of d's authorization server whose client ID
// is clientID, creating it when there is none, and reports whether it
// created it. A server holds one per authorization server, since an app
// holds its server's endpoints.
func (e *Engine) cimdApp(ctx context.Context, d *Discovery, clientID string) (*connection.App, bool, error) {
	// One process creates an authorization server's app once; two
	// processes that race leave two apps of one client, which work alike.
	e.mcpApps.Lock()
	defer e.mcpApps.Unlock()
	apps, err := e.store.ListApps(ctx)
	if err != nil {
		return nil, false, err
	}
	// Every cimd app has one client ID, and a discovered authorization
	// server names any endpoints it likes, so only an app with all of its
	// endpoints is its own; another server's token URL alone is not.
	for _, app := range apps {
		if app.Provider == connection.ProviderMCP && app.Kind == connection.AppKindCIMD &&
			app.ClientID == clientID && app.Endpoints != nil && *app.Endpoints == d.Endpoints {
			return app, false, nil
		}
	}
	created, err := e.store.CreateApp(ctx, &connection.App{
		Name:       issuerName(d.Endpoints.Issuer),
		Provider:   connection.ProviderMCP,
		Kind:       connection.AppKindCIMD,
		ClientID:   clientID,
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &d.Endpoints,
	})
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// dcrApp registers a client for the connection with d's authorization
// server, and stores it as a dcr app. The client redirects to the server
// callback when the server has a public URL, and otherwise to the paste
// redirect, which a server that follows OAuth 2.1 also matches for a
// loopback listener on any port.
func (e *Engine) dcrApp(ctx context.Context, registrar Registrar, d *Discovery, opts MCPClientOptions) (*connection.App, error) {
	redirect := Redirect{Mode: RedirectPaste, URI: pasteRedirectURI}
	if opts.PublicURL != "" {
		redirect = Redirect{Mode: RedirectServerCallback, URI: strings.TrimRight(opts.PublicURL, "/") + CallbackPath}
	}
	app, err := registrar.Register(ctx, d, redirect)
	if err != nil {
		return nil, err
	}
	app.Name = opts.Name
	if app.ClientType == connection.ClientTypeWeb {
		app.CallbackURI = opts.CallbackURI
	}
	return e.store.CreateApp(ctx, app)
}

// noMCPClient is the failure for an authorization server that takes no
// client Dagu can obtain, or none of the kind opts names, saying what to
// register instead.
func noMCPClient(d *Discovery, opts MCPClientOptions) error {
	redirect := pasteRedirectURI
	if opts.PublicURL != "" {
		redirect = strings.TrimRight(opts.PublicURL, "/") + CallbackPath
	}
	var why string
	switch {
	case opts.Client == connection.AppKindCIMD && !d.ClientMetadataDocuments:
		why = "takes no Client ID Metadata Document"
	case opts.Client == connection.AppKindCIMD:
		why = "takes a Client ID Metadata Document, but this server has no public HTTPS URL to serve it at"
	case opts.Client == connection.AppKindDCR:
		why = "offers no dynamic client registration"
	case d.ClientMetadataDocuments:
		why = "offers no dynamic client registration, and this server has no public HTTPS URL for a Client ID Metadata Document"
	default:
		why = "offers neither dynamic client registration nor Client ID Metadata Documents"
	}
	return fmt.Errorf("%w: authorization server %s %s. Register a client there with the redirect URI %s, have an admin add it as an %s app with the authorize URL %s and the token URL %s, and name that app",
		ErrUnsupported, d.Endpoints.Issuer, why, redirect, connection.ProviderMCP, d.Endpoints.Authorize, d.Endpoints.Token)
}

// issuerName names the cimd app of the authorization server issuer.
func issuerName(issuer string) string {
	if u, err := url.Parse(issuer); err == nil && u.Host != "" {
		return "MCP " + u.Host
	}
	return "MCP " + issuer
}

// ClientMetadataURL returns the URL of the Client ID Metadata Document of a
// server whose public URL is publicURL, or empty when that URL is not
// HTTPS, since an authorization server fetches the document only over
// HTTPS.
func ClientMetadataURL(publicURL string) string {
	u, err := url.Parse(strings.TrimSpace(publicURL))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return strings.TrimRight(u.String(), "/") + ClientMetadataPath
}

// ClientMetadata returns the Client ID Metadata Document of a server whose
// public URL is publicURL. It describes Dagu as a public client that
// redirects to the server callback. It reports false when publicURL is not
// HTTPS.
func ClientMetadata(publicURL string) ([]byte, bool) {
	clientID := ClientMetadataURL(publicURL)
	if clientID == "" {
		return nil, false
	}
	base := strings.TrimSuffix(clientID, ClientMetadataPath)
	doc, err := json.Marshal(map[string]any{
		"client_id":                  clientID,
		"client_name":                clientName,
		"client_uri":                 base,
		"redirect_uris":              []string{base + CallbackPath},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	return doc, err == nil
}
