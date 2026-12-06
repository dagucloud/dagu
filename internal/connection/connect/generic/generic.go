// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package generic connects any OAuth 2.0 server that an admin registers as
// an oauth2 app, with the authorization code or device code grant. The
// app names the server's endpoints, and the connection its scopes and
// bound hosts, so no preset is involved and no service is probed after
// consent.
package generic

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
)

const (
	// idTokenField is the token response field of an OpenID Connect
	// server's ID token.
	idTokenField = "id_token"
	// refreshTokenHint names the kind of token a revocation is of.
	refreshTokenHint = "refresh_token"
)

// errInvalidClient is the token endpoint's answer for a client it does not
// accept.
const errInvalidClient = "invalid_client"

// hostAuthorizationParams are the authorization parameters that an app
// sends by default, keyed by the host of its authorization URL. Google
// issues a refresh token only with access_type=offline, and on every
// consent only with prompt=consent.
var hostAuthorizationParams = map[string]map[string]string{
	"accounts.google.com": {"access_type": "offline", "prompt": "consent"},
}

var (
	_ connect.Provider = (*Provider)(nil)
	_ connect.Revoker  = (*Provider)(nil)
	_ connect.Advisor  = (*Provider)(nil)

	_ connect.DeviceAuthorizer = (*Provider)(nil)
)

// Provider connects the servers of oauth2 apps.
type Provider struct {
	client *http.Client
}

// New returns a provider.
func New() *Provider {
	return &Provider{
		// A token endpoint does not redirect, and following one could send
		// the client secret or the code to another URL.
		client: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ParseClientFile refuses every file: an oauth2 app is registered from
// its endpoints, client ID, and secret.
func (p *Provider) ParseClientFile([]byte, connect.RedirectOptions) (*connection.App, error) {
	return nil, fmt.Errorf("%w: an %s app is registered from its endpoints, client ID, and secret, not a client file", connection.ErrInvalid, connection.ProviderOAuth2)
}

// Endpoint returns the authorization, token, and device authorization URLs
// that app names, of which only the token URL is required. The client
// sends its secret as the app's TokenAuth says, the same way as the
// broker's refreshes do, so a server that takes the exchange takes them
// too. A public client sends only its client ID.
func (p *Provider) Endpoint(app *connection.App) (oauth2.Endpoint, error) {
	if app.Endpoints == nil || app.Endpoints.Token == "" {
		return oauth2.Endpoint{}, errors.New("the app names no token URL")
	}
	style := oauth2.AuthStyleInParams
	if app.UsesBasicAuth() {
		style = oauth2.AuthStyleInHeader
	}
	return oauth2.Endpoint{
		AuthURL:       app.Endpoints.Authorize,
		TokenURL:      app.Endpoints.Token,
		DeviceAuthURL: app.Endpoints.Device,
		AuthStyle:     style,
	}, nil
}

// DeviceAuth asks the app's device authorization URL for a device code
// (RFC 8628, section 3.1), giving up when ctx ends. An app without one
// fails.
func (p *Provider) DeviceAuth(ctx context.Context, cfg *oauth2.Config) (*oauth2.DeviceAuthResponse, error) {
	if cfg.Endpoint.DeviceAuthURL == "" {
		return nil, errors.New("the app names no device authorization URL")
	}
	grant := grantOf(cfg)
	grant.Scopes = cfg.Scopes
	auth, err := grant.DeviceAuthorize(ctx, cfg.Endpoint.DeviceAuthURL)
	if te, ok := errors.AsType[*oauthrefresh.TokenError](err); ok {
		return nil, &oauth2.RetrieveError{ErrorCode: te.Code, ErrorDescription: te.Description}
	}
	if err != nil {
		return nil, err
	}
	resp := &oauth2.DeviceAuthResponse{
		DeviceCode:              auth.DeviceCode,
		UserCode:                auth.UserCode,
		VerificationURI:         auth.VerificationURI,
		VerificationURIComplete: auth.VerificationURIComplete,
		Interval:                auth.Interval,
	}
	if auth.ExpiresIn > 0 {
		resp.Expiry = time.Now().Add(time.Duration(auth.ExpiresIn) * time.Second)
	}
	return resp, nil
}

// DeviceToken asks the token URL once for the tokens of deviceCode, sending
// the client's credentials as the code exchange does. A server error
// without an OAuth error, and a transport failure other than an unknown
// host or a certificate that fails verification, may pass.
func (p *Provider) DeviceToken(ctx context.Context, cfg *oauth2.Config, deviceCode string) (*oauth2.Token, error) {
	token, err := grantOf(cfg).DeviceCode(ctx, deviceCode)
	if te, ok := errors.AsType[*oauthrefresh.TokenError](err); ok {
		return nil, &oauth2.RetrieveError{ErrorCode: te.Code, ErrorDescription: te.Description}
	}
	if se, ok := errors.AsType[*oauthrefresh.StatusError](err); ok && se.StatusCode >= http.StatusInternalServerError {
		return nil, fmt.Errorf("%w: %w", connect.ErrTransient, err)
	}
	// A failed request and a response body that stops arriving are both
	// net errors.
	if _, ok := errors.AsType[net.Error](err); ok && transportMayPass(err) {
		return nil, fmt.Errorf("%w: %w", connect.ErrTransient, err)
	}
	return token, err
}

// grantOf returns the requests of cfg's client, which send its secret as
// the code exchange does.
func grantOf(cfg *oauth2.Config) oauthrefresh.Grant {
	return oauthrefresh.Grant{
		TokenURL:     cfg.Endpoint.TokenURL,
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		BasicAuth:    cfg.Endpoint.AuthStyle == oauth2.AuthStyleInHeader,
	}
}

// transportMayPass reports whether err, a request's transport failure, may
// pass on its own, as a timeout or a reset connection does. A host that
// does not exist or a certificate that fails verification lasts until an
// admin fixes the app, so it may not.
func transportMayPass(err error) bool {
	if dns, ok := errors.AsType[*net.DNSError](err); ok && dns.IsNotFound {
		return false
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return false
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return false
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return false
	}
	_, invalid := errors.AsType[x509.CertificateInvalidError](err)
	return !invalid
}

// AuthorizationParams returns the app's authorization parameters over the
// defaults of the host of its authorization URL, so a value the app sets
// wins. A name that the authorization URL's own query has keeps that
// value, since a request sends each parameter once (RFC 6749, section
// 3.1).
func (p *Provider) AuthorizationParams(app *connection.App, _ *connection.Connection) []oauth2.AuthCodeOption {
	var host string
	var query url.Values
	if app.Endpoints != nil {
		if u, err := url.Parse(app.Endpoints.Authorize); err == nil {
			host, query = strings.ToLower(u.Hostname()), u.Query()
		}
	}
	params := make(map[string]string)
	maps.Copy(params, hostAuthorizationParams[host])
	maps.Copy(params, app.AuthorizationParams)
	opts := make([]oauth2.AuthCodeOption, 0, len(params))
	for key, value := range params {
		if !query.Has(key) {
			opts = append(opts, oauth2.SetAuthURLParam(key, value))
		}
	}
	return opts
}

// Exchange trades code for tokens.
func (p *Provider) Exchange(ctx context.Context, cfg *oauth2.Config, _ *connection.Connection, code string, opts ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	return cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, opts...)
}

// idClaims are the claims of an ID token that Identity reads.
type idClaims struct {
	Audience          audience `json:"aud"`
	Subject           string   `json:"sub"`
	Email             string   `json:"email"`
	EmailVerified     flag     `json:"email_verified"`
	PreferredUsername string   `json:"preferred_username"`
	Name              string   `json:"name"`
}

// Identity reads the account from the ID token that an OpenID Connect
// server returns when the connection asks for the openid scope. The token
// came from the token endpoint that the admin entered, which authenticates
// it (OpenID Connect Core, section 3.1.3.7), so its signature is not
// checked; it must name the app's client as its audience. The account ID
// is its sub, and its email is vouched for when the server reports it as
// verified. Without an ID token, the server names no account, and the
// identity is empty.
func (p *Provider) Identity(_ context.Context, app *connection.App, token *oauth2.Token) (connect.Identity, error) {
	raw, _ := token.Extra(idTokenField).(string)
	if raw == "" {
		return connect.Identity{}, nil
	}
	claims, err := parseIDToken(raw)
	if err != nil {
		return connect.Identity{}, err
	}
	if !slices.Contains(claims.Audience, app.ClientID) {
		return connect.Identity{}, errors.New("the ID token is for another client")
	}
	if claims.Subject == "" {
		return connect.Identity{}, errors.New("the ID token names no subject")
	}
	id := connect.Identity{
		Account:   firstOf(claims.Email, claims.PreferredUsername, claims.Name, claims.Subject),
		AccountID: claims.Subject,
	}
	if claims.EmailVerified {
		id.VouchedEmail = claims.Email
	}
	return id, nil
}

// Probe checks nothing: an oauth2 connection has no services.
func (p *Provider) Probe(context.Context, *connection.App, *connection.Connection, *oauth2.Token) []connection.Probe {
	return nil
}

// ConsentFix explains invalid_client, which a server also answers to a
// client that sends its secret in a way it does not take.
func (p *Provider) ConsentFix(code string, app *connection.App, _ string) string {
	if code != errInvalidClient {
		return ""
	}
	if app.ClientSecret == "" {
		return "The client ID is wrong, or the server needs a client secret: register the app with one."
	}
	other := connection.TokenAuthPost
	if !app.UsesBasicAuth() {
		other = connection.TokenAuthBasic
	}
	return fmt.Sprintf("The client ID or secret is wrong, or the server takes the secret another way: set the app's token_auth to %s.", other)
}

// RefreshTokenFix gives no advice: RFC 6749 defines no refresh token end
// for a server to report.
func (p *Provider) RefreshTokenFix(time.Duration) string {
	return ""
}

// RevokeScope reports that a server's revocation may end the account's
// whole grant to the client, since RFC 7009 leaves that to the server.
func (p *Provider) RevokeScope() connect.RevokeScope {
	return connect.RevokesGrant
}

// Revoke revokes refreshToken at the app's revoke URL (RFC 7009). An app
// without one fails with connect.ErrNotRevocable.
func (p *Provider) Revoke(ctx context.Context, app *connection.App, refreshToken string) error {
	if app.Endpoints == nil || app.Endpoints.Revoke == "" {
		return connect.ErrNotRevocable
	}
	grant := oauthrefresh.Grant{ClientID: app.ClientID, ClientSecret: app.ClientSecret, BasicAuth: app.UsesBasicAuth()}
	return grant.Revoke(ctx, app.Endpoints.Revoke, refreshToken, refreshTokenHint)
}

// parseIDToken decodes the claims of a JWT.
func parseIDToken(raw string) (idClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return idClaims{}, errors.New("the ID token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return idClaims{}, errors.New("the ID token's claims are not base64url")
	}
	var claims idClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return idClaims{}, errors.New("the ID token holds no JSON claims")
	}
	return claims, nil
}

// audience is an ID token's aud claim, a string or an array of strings.
type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

// flag is a JSON boolean that also reads the string "true", as some servers
// write email_verified.
type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case bool:
		*f = flag(v)
	case string:
		*f = flag(v == "true")
	}
	return nil
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
