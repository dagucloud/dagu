// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package mcpauth connects any remote MCP server that follows the MCP
// authorization spec, as an mcp connection:
//
//	MCP server --401 WWW-Authenticate--> protected resource metadata (RFC 9728)
//	    --> authorization server metadata (RFC 8414), issuer checked
//	    --> client: Client ID Metadata Document, or registration (RFC 7591)
//	    --> authorization code with PKCE and resource (RFC 8707)
//
// The token requests, the account, and revocation are those of an oauth2
// app, with the resource added to each token request.
package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/generic"
)

const (
	// resourceParam names the server a token is for (RFC 8707).
	resourceParam = "resource"
	offlineAccess = "offline_access"
	pkceS256      = "S256"
	// discoveryTimeout bounds one discovery or registration, with every
	// request and redirect in it.
	discoveryTimeout = 30 * time.Second
	// requestTimeout bounds each request.
	requestTimeout = 10 * time.Second
	maxRedirects   = 5
	// maxChallengeBody bounds what is read of the MCP server's answer to
	// the call without a token, which only its headers matter in.
	maxChallengeBody = 64 << 10
	clientName       = "Dagu"
)

// Token endpoint auth methods, as RFC 7591 names them.
const (
	authNone       = "none"
	authSecretPost = "client_secret_post"
	authSecretBase = "client_secret_basic"
)

// initializeRequest is the MCP request that the call without a token
// sends, which a server that needs authorization answers with 401.
const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"Dagu","version":"1"}}}`

var (
	_ connect.Provider  = (*Provider)(nil)
	_ connect.Registrar = (*Provider)(nil)
	_ connect.Revoker   = (*Provider)(nil)
)

// Provider connects MCP servers, and finds and registers their clients.
type Provider struct {
	*generic.Provider
	// base is the transport that discovery and registration build on.
	base *http.Transport
	// lookup returns the addresses of host.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// New returns a provider.
func New() *Provider {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		base = &http.Transport{Proxy: http.ProxyFromEnvironment}
	} else {
		base = base.Clone()
	}
	return &Provider{
		Provider: generic.New(),
		base:     base,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
}

// ParseClientFile refuses every file: an mcp app that a user registers is
// added from its endpoints, client ID, and secret.
func (p *Provider) ParseClientFile([]byte, connect.RedirectOptions) (*connection.App, error) {
	return nil, fmt.Errorf("%w: an %s app is registered from its endpoints, client ID, and secret, not a client file", connection.ErrInvalid, connection.ProviderMCP)
}

// AuthorizationParams adds the connection's MCP server as the resource.
func (p *Provider) AuthorizationParams(_ *connection.App, conn *connection.Connection) []oauth2.AuthCodeOption {
	return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam(resourceParam, conn.Resource)}
}

// Exchange trades code for tokens of the connection's MCP server. The
// token endpoint does not redirect, and following one could send the code
// or the client secret to another URL.
func (p *Provider) Exchange(ctx context.Context, cfg *oauth2.Config, conn *connection.Connection, code string, opts ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	client := &http.Client{
		Transport: p.base.Clone(),
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	opts = append(slices.Clip(opts), oauth2.SetAuthURLParam(resourceParam, conn.Resource))
	return cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, client), code, opts...)
}

// ConsentFix explains an authorization server's refusal of a cimd client,
// which it gives when it cannot fetch the Client ID Metadata Document, and
// otherwise gives the advice of an oauth2 app.
func (p *Provider) ConsentFix(code string, app *connection.App, redirectURI string) string {
	if app.Kind == connection.AppKindCIMD && slices.Contains(cimdRefusals, code) {
		return fmt.Sprintf("The authorization server refused this server's Client ID Metadata Document at %s, which it must be able to fetch from this server's public URL. Remove the connection, and add it again with the dcr client.", app.ClientID)
	}
	return p.Provider.ConsentFix(code, app, redirectURI)
}

// cimdRefusals are the consent errors of an authorization server that
// could not use a Client ID Metadata Document as a client ID.
var cimdRefusals = []string{"invalid_client", "unauthorized_client", "invalid_request"}

// Discover reads the authorization metadata of the MCP server at resource.
// It calls the server without a token for the resource_metadata of its
// challenge, falls back to the protected resource metadata's well-known
// URLs, and accepts the authorization server's metadata only when its
// issuer matches and it offers PKCE with S256. Every URL it fetches, and
// every redirect it follows, is HTTPS. Unless the MCP server itself is at
// an internal address, none reaches one, and neither does the token or
// revocation endpoint.
func (p *Provider) Discover(ctx context.Context, resource string) (*connect.Discovery, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	r, err := p.reach(ctx, resource)
	if err != nil {
		return nil, err
	}
	metadataURL, challenged := p.challenge(ctx, p.client(r, false), resource)
	client := p.client(r, true)
	prm, err := protectedResource(ctx, client, resource, metadataURL)
	if err != nil {
		return nil, err
	}
	issuer := prm.AuthorizationServers[0]
	if err := requireHTTPS("authorization server", issuer); err != nil {
		return nil, err
	}
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	switch {
	case err != nil:
		return nil, failed("read the metadata of authorization server %s: %v", issuer, err)
	case asm == nil:
		return nil, failed("authorization server %s publishes no metadata (RFC 8414)", issuer)
	case !slices.Contains(asm.CodeChallengeMethodsSupported, pkceS256):
		return nil, failed("authorization server %s does not offer PKCE with S256", issuer)
	}
	for _, endpoint := range []struct {
		name, url string
		optional  bool
	}{
		{"authorization endpoint", asm.AuthorizationEndpoint, false},
		{"token endpoint", asm.TokenEndpoint, false},
		{"registration endpoint", asm.RegistrationEndpoint, true},
		{"revocation endpoint", asm.RevocationEndpoint, true},
	} {
		if endpoint.optional && endpoint.url == "" {
			continue
		}
		if err := requireHTTPS(endpoint.name, endpoint.url); err != nil {
			return nil, err
		}
	}
	// Discovery and registration dial through a guard; tokens are
	// requested later, so their endpoints are checked now.
	if !r.internal {
		for _, endpoint := range []string{asm.TokenEndpoint, asm.RevocationEndpoint} {
			if err := p.requirePublic(ctx, endpoint); err != nil {
				return nil, err
			}
		}
	}
	scopes := challenged
	if len(scopes) == 0 {
		scopes = prm.ScopesSupported
	}
	if slices.Contains(asm.ScopesSupported, offlineAccess) && !slices.Contains(scopes, offlineAccess) {
		scopes = append(slices.Clip(scopes), offlineAccess)
	}
	return &connect.Discovery{
		Resource: resource,
		Internal: r.internal,
		Endpoints: connection.Endpoints{
			Authorize:        asm.AuthorizationEndpoint,
			Token:            asm.TokenEndpoint,
			Revoke:           asm.RevocationEndpoint,
			Issuer:           asm.Issuer,
			IssuerInResponse: asm.AuthorizationResponseIssParameterSupported,
		},
		RegistrationURL:         asm.RegistrationEndpoint,
		ClientMetadataDocuments: asm.ClientIDMetadataDocumentSupported,
		TokenAuthMethods:        asm.TokenEndpointAuthMethodsSupported,
		Scopes:                  scopes,
	}, nil
}

// Register registers a public client for redirect with d's authorization
// server (RFC 7591), with a secret only when the server takes no public
// client. The request follows no redirect, and reaches an internal
// address only when discovery found the MCP server at one.
func (p *Provider) Register(ctx context.Context, d *connect.Discovery, redirect connect.Redirect) (*connection.App, error) {
	if d.RegistrationURL == "" {
		return nil, failed("authorization server %s offers no client registration", d.Endpoints.Issuer)
	}
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	clientType, appType := connection.ClientTypeWeb, "web"
	if redirect.Mode != connect.RedirectServerCallback {
		clientType, appType = connection.ClientTypeDesktop, "native"
	}
	resp, err := oauthex.RegisterClient(ctx, d.RegistrationURL, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirect.URI},
		TokenEndpointAuthMethod: tokenAuthMethod(d.TokenAuthMethods),
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		ClientName:              clientName,
		Scope:                   strings.Join(d.Scopes, " "),
		ApplicationType:         appType,
	}, p.client(reach{internal: d.Internal}, false))
	if err != nil {
		return nil, registrationError(d.Endpoints.Issuer, err)
	}
	app := &connection.App{
		Provider:     connection.ProviderMCP,
		Kind:         connection.AppKindDCR,
		ClientID:     resp.ClientID,
		ClientSecret: resp.ClientSecret,
		ClientType:   clientType,
		Endpoints:    &d.Endpoints,
	}
	if resp.ClientSecret != "" && resp.TokenEndpointAuthMethod == authSecretPost {
		app.TokenAuth = connection.TokenAuthPost
	}
	return app, nil
}

// challenge calls the MCP server at resource without a token, as discovery
// in the MCP authorization spec starts, and returns the resource_metadata
// URL and the scopes that its Bearer challenge names. A server that
// answers otherwise names neither.
func (p *Provider) challenge(ctx context.Context, client *http.Client, resource string) (string, []string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resource, strings.NewReader(initializeRequest))
	if err != nil {
		return "", nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return "", nil
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxChallengeBody))
	if resp.StatusCode != http.StatusUnauthorized {
		return "", nil
	}
	challenges, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return "", nil
	}
	for _, c := range challenges {
		if c.Scheme == "bearer" {
			return c.Params["resource_metadata"], strings.Fields(c.Params["scope"])
		}
	}
	return "", nil
}

// protectedResource returns the protected resource metadata of resource:
// from metadataURL when its challenge named one, else from the well-known
// URL at its path, else from the one at its root, which describes the
// origin. Each must name the resource it was fetched for, and at least one
// authorization server.
func protectedResource(ctx context.Context, client *http.Client, resource, metadataURL string) (*oauthex.ProtectedResourceMetadata, error) {
	type candidate struct{ url, resource string }
	var candidates []candidate
	if metadataURL != "" {
		candidates = append(candidates, candidate{metadataURL, resource})
	}
	u, err := url.Parse(resource)
	if err != nil {
		return nil, failed("parse the MCP server URL: %v", err)
	}
	wellKnown, origin := *u, *u
	origin.Path, origin.RawPath, origin.RawQuery, origin.ForceQuery, origin.Fragment = "", "", "", false, ""
	wellKnown.RawQuery, wellKnown.ForceQuery, wellKnown.Fragment = "", false, ""
	if u.Path != "" && u.Path != "/" {
		wellKnown.Path, wellKnown.RawPath = "/.well-known/oauth-protected-resource"+u.Path, ""
		candidates = append(candidates, candidate{wellKnown.String(), resource})
	}
	wellKnown.Path, wellKnown.RawPath = "/.well-known/oauth-protected-resource", ""
	candidates = append(candidates, candidate{wellKnown.String(), origin.String()})

	var last error
	for _, c := range candidates {
		if err := requireHTTPS("protected resource metadata", c.url); err != nil {
			last = err
			continue
		}
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, c.url, c.resource, client)
		if err != nil {
			last = err
			continue
		}
		if len(prm.AuthorizationServers) == 0 {
			return nil, failed("the protected resource metadata at %s names no authorization server", c.url)
		}
		return prm, nil
	}
	return nil, failed("read the protected resource metadata (RFC 9728) of %s: %v", resource, last)
}

// reach is what the clients of one discovery or registration may dial.
type reach struct {
	// internal reports that every address of the MCP server's host is
	// internal: loopback, private, link-local, or otherwise not public.
	// Its discovery may reach other internal addresses, since a person
	// chose to connect it.
	internal bool
	// host and addrs are the MCP server's hostname and the addresses it
	// was classified by, the only ones a dial to the host reaches, so a
	// later DNS answer cannot change the classification.
	host  string
	addrs []netip.Addr
}

// reach resolves the host of resource once and classifies it.
func (p *Provider) reach(ctx context.Context, resource string) (reach, error) {
	u, err := url.Parse(resource)
	if err != nil {
		return reach{}, failed("parse the MCP server URL: %v", err)
	}
	addrs, err := p.lookup(ctx, u.Hostname())
	if err != nil {
		return reach{}, failed("resolve %s: %v", u.Hostname(), err)
	}
	if len(addrs) == 0 {
		return reach{}, failed("%s has no address", u.Hostname())
	}
	// A host with one public address is public: its DNS, not the person
	// who entered the URL, would otherwise decide that discovery may reach
	// internal addresses.
	return reach{
		internal: !slices.ContainsFunc(addrs, func(a netip.Addr) bool { return !netutil.IsPrivateAddr(a) }),
		host:     normalHost(u.Hostname()),
		addrs:    addrs,
	}, nil
}

// requirePublic fails when the host of raw, an endpoint of a public MCP
// server's authorization server, has an internal address.
func (p *Provider) requirePublic(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return failed("parse %s: %v", raw, err)
	}
	addrs, err := p.lookup(ctx, u.Hostname())
	if err != nil {
		return failed("resolve %s: %v", u.Hostname(), err)
	}
	if slices.ContainsFunc(addrs, netutil.IsPrivateAddr) {
		return failed("%s resolves to an internal address, where a public MCP server may not send Dagu", u.Hostname())
	}
	return nil
}

// client returns an HTTP client for discovery and registration. Each
// request and the whole call are bounded. With follow, it follows up to
// maxRedirects redirects, each to HTTPS; without, it follows none. A dial
// to the MCP server's host reaches only the addresses of r. Unless
// r.internal, no other direct dial reaches an internal address, checked as
// it dials, which also guards a redirect and a name that resolves
// differently later. Only a dial to the proxy that the transport picked
// for a request is exempt, since the proxy, not Dagu, reaches the server.
// An internal MCP server is reached directly, never through a proxy, which
// would resolve its host on its own and could reach another server.
func (p *Provider) client(r reach, follow bool) *http.Client {
	transport := p.base.Clone()
	var proxies sync.Map
	if pick := transport.Proxy; pick != nil {
		transport.Proxy = func(req *http.Request) (*url.URL, error) {
			if r.internal && r.host != "" && normalHost(req.URL.Hostname()) == r.host {
				return nil, nil
			}
			proxy, err := pick(req)
			switch {
			case err != nil:
				return nil, err
			case proxy != nil:
				proxies.Store(proxyAddr(proxy), true)
				return proxy, nil
			}
			// A dial to a proxy's address skips the guard, so a request
			// that would go there directly, as a redirect to a service on
			// the proxy's port could, is refused.
			if _, ok := proxies.Load(proxyAddr(req.URL)); ok {
				return nil, errors.New("refused a direct request to the proxy's address")
			}
			return nil, nil
		}
	}
	plain := &net.Dialer{Timeout: requestTimeout}
	guarded := &net.Dialer{Timeout: requestTimeout, Control: refuseInternal}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, ok := proxies.Load(normalHostPort(address)); ok {
			return plain.DialContext(ctx, network, address)
		}
		dialer := guarded
		if r.internal {
			dialer = plain
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil || r.host == "" || normalHost(host) != r.host {
			return dialer.DialContext(ctx, network, address)
		}
		var last error
		for _, addr := range r.addrs {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}
	return &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			switch {
			case !follow:
				return errors.New("the server redirected the request, which Dagu does not follow")
			case len(via) >= maxRedirects:
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			case req.URL.Scheme != "https":
				return errors.New("refused a redirect to a URL that is not HTTPS")
			}
			return nil
		},
	}
}

// refuseInternal is a dialer's Control that refuses an internal address.
func refuseInternal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || netutil.IsPrivateAddr(addr) {
		return fmt.Errorf("%s is an internal address, where a public MCP server may not send Dagu", host)
	}
	return nil
}

// proxyPorts are the ports of proxy and server URLs that name none.
var proxyPorts = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}

// proxyAddr returns the canonical host:port that a transport dials to reach u,
// a proxy or a server.
func proxyAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = proxyPorts[strings.ToLower(u.Scheme)]
	}
	return net.JoinHostPort(normalHost(u.Hostname()), port)
}

// normalHostPort returns address with its host in canonical form.
func normalHostPort(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return net.JoinHostPort(normalHost(host), port)
}

// normalHost returns host in lower case without one trailing dot, and with IP
// addresses in canonical unmapped form.
func normalHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String()
	}
	return host
}

// requireHTTPS fails unless raw is an absolute HTTPS URL without user
// info. what names the URL in the error.
func requireHTTPS(what, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return failed("the %s URL %q is not an HTTPS URL", what, raw)
	}
	return nil
}

// tokenAuthMethod returns how a registered client authenticates at the
// token endpoint: as a public client, which PKCE protects, unless the
// authorization server names the methods it takes without none.
func tokenAuthMethod(supported []string) string {
	switch {
	case len(supported) == 0, slices.Contains(supported, authNone):
		return authNone
	case slices.Contains(supported, authSecretPost):
		return authSecretPost
	}
	return authSecretBase
}

// registrationError is the failure of a registration at issuer. Only the
// server's OAuth error and a transport error are quoted, since another
// answer's body may hold the client secret it issued.
func registrationError(issuer string, err error) error {
	if regErr, ok := errors.AsType[*oauthex.ClientRegistrationError](err); ok {
		description, _, _ := strings.Cut(strings.TrimSpace(regErr.ErrorDescription), "\n")
		return failed("authorization server %s refused to register a client: %s %s", issuer, regErr.ErrorCode, description)
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return failed("register a client at %s: %v", issuer, urlErr.Err)
	}
	return failed("register a client at %s: its answer is not a client registration", issuer)
}

func failed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", connect.ErrDiscoveryFailed, fmt.Sprintf(format, args...))
}
