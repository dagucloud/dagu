// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package microsoft connects Microsoft 365 accounts with the authorization
// code grant. After consent it reads each Graph service once.
package microsoft

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
)

const (
	loginURL = "https://login.microsoftonline.com/"
	// graphPrefix starts a Graph scope that Microsoft reports in full,
	// such as https://graph.microsoft.com/Mail.Read.
	graphPrefix = "https://graph.microsoft.com/"
	graphURL    = "https://graph.microsoft.com/v1.0"
)

// Pages of the Microsoft Entra admin center that the fixes link to.
const (
	appRegistrationsPage = "https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade"
	appPage              = "https://entra.microsoft.com/#view/Microsoft_AAD_RegisteredApps/ApplicationMenuBlade/~/"
	enterpriseAppsPage   = "https://entra.microsoft.com/#view/Microsoft_AAD_IAM/StartboardApplicationsMenuBlade/~/AppAppsPreview"
)

// Consent errors that Microsoft reports and that have a fix.
const (
	errAccessDenied        = "access_denied"
	errConsentRequired     = "consent_required"
	errInvalidRequest      = "invalid_request"
	errUnauthorizedClient  = "unauthorized_client"
	errInvalidClient       = "invalid_client"
	errInteractionRequired = "interaction_required"
)

const (
	// maxBody bounds the response body that a probe reads.
	maxBody = 64 << 10
	// selectAccount lets a browser signed in to one account sign in
	// another, such as a manager signing in a shared mailbox's owner.
	selectAccount = "select_account"
)

// tokenFields are the fields of Microsoft's token response.
var tokenFields = []string{
	"access_token", "token_type", "expires_in", "ext_expires_in", "refresh_token",
	"refresh_token_expires_in", "scope", "id_token",
}

// probes read one Graph object of each service that its read scopes
// reach.
var probes = map[string]string{
	"mail":     graphURL + "/me/mailFolders/inbox?$select=id",
	"calendar": graphURL + "/me/calendar?$select=id",
	"files":    graphURL + "/me/drive?$select=id",
}

var (
	_ connect.Provider = (*Provider)(nil)
	_ connect.Advisor  = (*Provider)(nil)
	_ connect.Guide    = (*Provider)(nil)
)

// Config is what a Provider needs.
type Config struct {
	// transport replaces http.DefaultTransport in tests.
	transport http.RoundTripper
}

// Provider connects Microsoft accounts. Microsoft offers no endpoint that
// revokes one refresh token, so Remove revokes nothing.
type Provider struct {
	client *http.Client
}

// New returns a provider over cfg.
func New(cfg Config) *Provider {
	transport := cfg.transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Provider{
		// No endpoint redirects, and net/http would forward the token on a
		// redirect to the same host or a subdomain over any scheme or port.
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ParseClientFile refuses every file: Microsoft issues none, so an app is
// registered from its client ID, secret, and tenant.
func (p *Provider) ParseClientFile([]byte, connect.RedirectOptions) (*connection.App, error) {
	return nil, fmt.Errorf("%w: Microsoft issues no client file; register the app with its client ID, client secret, and tenant", connection.ErrInvalid)
}

// Endpoint returns the authorization and token URLs of app's tenant.
func (p *Provider) Endpoint(app *connection.App) (oauth2.Endpoint, error) {
	return oauth2.Endpoint{
		AuthURL:   loginURL + url.PathEscape(app.Tenant) + "/oauth2/v2.0/authorize",
		TokenURL:  oauthrefresh.MicrosoftTokenURL(app.Tenant),
		AuthStyle: oauth2.AuthStyleInParams,
	}, nil
}

// AuthorizationParams asks Microsoft to let the person pick the account.
func (p *Provider) AuthorizationParams(*connection.Connection) []oauth2.AuthCodeOption {
	return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("prompt", selectAccount)}
}

// Exchange trades code for tokens. Their granted scopes name each
// requested scope as it was requested, so none shows as missing for its
// spelling.
func (p *Provider) Exchange(ctx context.Context, cfg *oauth2.Config, _ *connection.Connection, code string, opts ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	token, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, opts...)
	if err != nil {
		return nil, err
	}
	return withRequestedNames(token, cfg.Scopes), nil
}

// idClaims are the claims of a Microsoft ID token that Identity reads.
type idClaims struct {
	Audience string `json:"aud"`
	Issuer   string `json:"iss"`
	// IdentityProvider differs from Issuer for an account of another
	// tenant, such as a guest.
	IdentityProvider  string `json:"idp"`
	TenantID          string `json:"tid"`
	ObjectID          string `json:"oid"`
	PreferredUsername string `json:"preferred_username"`
	Email             string `json:"email"`
	Name              string `json:"name"`
}

// Identity reads the account from the ID token of the exchange. The token
// came from Microsoft's token endpoint over TLS, which authenticates it
// (OpenID Connect Core, section 3.1.3.7), so its signature is not checked.
// The account ID is the tenant and object IDs. The account's name is
// vouched for only when the account belongs to the tenant ID the app
// names, whose admins own its names.
func (p *Provider) Identity(_ context.Context, app *connection.App, token *oauth2.Token) (connect.Identity, error) {
	raw, _ := token.Extra("id_token").(string)
	claims, err := parseIDToken(raw)
	if err != nil {
		return connect.Identity{}, err
	}
	if claims.Audience != app.ClientID {
		return connect.Identity{}, errors.New("microsoft's ID token is for another client")
	}
	if claims.TenantID == "" || claims.ObjectID == "" {
		return connect.Identity{}, errors.New("microsoft's ID token names no tenant or object ID")
	}
	id := connect.Identity{
		Account:   firstOf(claims.PreferredUsername, claims.Email, claims.Name),
		AccountID: claims.TenantID + "/" + claims.ObjectID,
		Tenant:    claims.TenantID,
	}
	member := claims.IdentityProvider == "" || claims.IdentityProvider == claims.Issuer
	if strings.EqualFold(claims.TenantID, app.Tenant) && member {
		id.VouchedEmail = claims.PreferredUsername
	}
	return id, nil
}

// parseIDToken decodes the claims of a JWT.
func parseIDToken(raw string) (idClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return idClaims{}, errors.New("microsoft returned no ID token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return idClaims{}, errors.New("microsoft's ID token is not base64url")
	}
	var claims idClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return idClaims{}, errors.New("microsoft's ID token holds no JSON claims")
	}
	return claims, nil
}

// Probe reads one Graph object of each of conn's services together. A
// service whose scopes Microsoft did not grant reports them without a
// call.
func (p *Provider) Probe(ctx context.Context, _ *connection.App, conn *connection.Connection, token *oauth2.Token) []connection.Probe {
	granted := grantedScopes(token, conn)
	return connect.ProbeServices(ctx, conn.Services, func(svc connection.Service) string {
		return p.probe(ctx, conn, svc, token, granted)
	})
}

// probe checks svc and returns its error, or "" when it works.
func (p *Provider) probe(ctx context.Context, conn *connection.Connection, svc connection.Service, token *oauth2.Token, granted []string) string {
	if missing := conn.MissingScopes(svc, granted); len(missing) > 0 {
		return fmt.Sprintf("Microsoft did not grant %s. Reconnect and accept every permission that the service asks for, or ask an admin to consent for the tenant.", strings.Join(missing, ", "))
	}
	probeURL, ok := probes[svc.Name]
	if !ok {
		return fmt.Sprintf("Microsoft has no service %q", svc.Name)
	}
	status, body, err := p.get(ctx, probeURL, token.AccessToken)
	if err != nil {
		return err.Error()
	}
	if status >= 200 && status < 300 {
		return ""
	}
	return graphError(svc.Name, status, body).Error()
}

// ConsentFix returns what to do about a consent error that Microsoft
// reports.
func (p *Provider) ConsentFix(code string, app *connection.App, redirectURI string) string {
	switch code {
	case errAccessDenied, errConsentRequired:
		return "The account declined, or the tenant lets only an admin consent to this app. An admin grants consent for the tenant under API permissions on " + appBlade(app, "CallAnAPI") + ", or approves the account's request under Admin consent requests in Enterprise applications."
	case errInteractionRequired:
		return "Microsoft needs the account to do more at sign-in, such as multifactor authentication that the tenant's Conditional Access policy requires. Sign in again and complete each step."
	case errInvalidRequest:
		return "If Microsoft names the redirect URI, register " + registeredURI(redirectURI) + " under Authentication on " + appBlade(app, "Authentication") + "."
	case errUnauthorizedClient:
		return "The app is not registered in the account's tenant, or its supported account types exclude the account. Check the app's tenant in Dagu, " + app.Tenant + ", and Supported account types on " + appBlade(app, "Authentication") + "."
	case errInvalidClient:
		return "The client ID or secret is wrong or expired, or the app's platform does not fit its client type: a web client sends a secret from Certificates & secrets, and a desktop client is registered under Mobile and desktop applications. Fix it on " + appBlade(app, "Overview") + ", then update the app in Dagu."
	}
	return ""
}

// RefreshTokenFix returns no advice: Microsoft reports no end for the
// refresh tokens of web and desktop clients.
func (p *Provider) RefreshTokenFix(time.Duration) string {
	return ""
}

// SetupLinks returns the Entra admin center's app registrations and
// enterprise applications, where an admin consents for the tenant.
func (p *Provider) SetupLinks() connect.SetupLinks {
	return connect.SetupLinks{Clients: appRegistrationsPage, AdminTrust: enterpriseAppsPage}
}

// EnableAPIsLink returns "": Graph needs no API enabled.
func (p *Provider) EnableAPIsLink([]string) string {
	return ""
}

// get sends a GET with token to url, and returns the status and at most
// maxBody bytes of the body.
func (p *Provider) get(ctx context.Context, url, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// graphError reports an unexpected answer of service's read, with Graph's
// error code and message.
func graphError(service string, status int, body []byte) error {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error.Code == "" {
		return fmt.Errorf("%s answered HTTP %d", service, status)
	}
	if e.Error.Message == "" {
		return fmt.Errorf("%s answered HTTP %d: %s", service, status, e.Error.Code)
	}
	return fmt.Errorf("%s answered HTTP %d: %s: %s", service, status, e.Error.Code, e.Error.Message)
}

// withRequestedNames returns token with each granted scope that matches a
// requested one, with or without Graph's prefix and in any case, named as
// it was requested.
func withRequestedNames(token *oauth2.Token, requested []string) *oauth2.Token {
	scope, ok := token.Extra("scope").(string)
	if !ok {
		return token
	}
	scopes := strings.Fields(scope)
	for i, s := range scopes {
		if unescaped, err := url.PathUnescape(s); err == nil {
			s = unescaped
		}
		short := s
		if len(s) > len(graphPrefix) && strings.EqualFold(s[:len(graphPrefix)], graphPrefix) {
			short = s[len(graphPrefix):]
		}
		scopes[i] = s
		for _, r := range requested {
			if strings.EqualFold(r, s) || strings.EqualFold(r, short) {
				scopes[i] = r
				break
			}
		}
	}
	extra := make(map[string]any, len(tokenFields))
	for _, field := range tokenFields {
		if v := token.Extra(field); v != nil && v != "" {
			extra[field] = v
		}
	}
	extra["scope"] = strings.Join(scopes, " ")
	return token.WithExtra(extra)
}

// grantedScopes returns the scopes that token was granted. A response
// without scope grants the requested scopes (RFC 6749, section 5.1).
func grantedScopes(token *oauth2.Token, conn *connection.Connection) []string {
	if scope, ok := token.Extra("scope").(string); ok && scope != "" {
		return strings.Fields(scope)
	}
	return conn.RequestedScopes()
}

// registeredURI returns the redirect URI to register for redirectURI.
// Microsoft ignores the port of a loopback redirect URI, so one
// registration without a port serves every port the CLI listens on.
func registeredURI(redirectURI string) string {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return redirectURI
	}
	u.Host = u.Hostname()
	return u.String() + " (in the app's manifest, under replyUrlsWithType, since the admin center refuses http loopback URIs)"
}

// appBlade returns the page of app's registration that blade names.
func appBlade(app *connection.App, blade string) string {
	return appPage + blade + "/appId/" + url.PathEscape(app.ClientID)
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
