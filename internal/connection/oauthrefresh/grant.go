// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package oauthrefresh refreshes OAuth access tokens with the refresh token
// grant and lets one caller at a time refresh a cached token.
package oauthrefresh

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	tokenRequestTimeout = 15 * time.Second
	maxTokenResponse    = 1 << 20
	deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"
	// maxExpiresIn caps a token's expires_in, in seconds, as
	// golang.org/x/oauth2 does, so arithmetic on its lifetime here and in
	// the token's consumers never overflows a time.Duration.
	maxExpiresIn = math.MaxInt32
)

// tokenHTTPClient follows no redirect, so a client secret or refresh token
// never reaches a URL other than the one configured. It owns its transport,
// so another caller's http.DefaultTransport.CloseIdleConnections cannot
// break a token request on a reused connection.
var tokenHTTPClient = &http.Client{
	Transport: newTokenTransport(),
	Timeout:   tokenRequestTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// newTokenTransport clones the default transport, or builds a fresh one when
// the default has been replaced by another RoundTripper type.
func newTokenTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t.Clone()
	}
	return &http.Transport{Proxy: http.ProxyFromEnvironment}
}

// RefreshFunc returns a new token. cached is the token held so far, or nil
// when there is none.
type RefreshFunc func(ctx context.Context, cached *oauth2.Token) (*oauth2.Token, error)

// Grant is a client's requests to one provider's token endpoint.
type Grant struct {
	TokenURL string
	ClientID string
	// ClientSecret is empty for a public client, which sends only its
	// client ID.
	ClientSecret string
	// RefreshToken is used until the endpoint returns a rotated one.
	RefreshToken string
	// Scopes are sent with the request when set. Microsoft requires them.
	Scopes []string
	// Resource, when set, names the server that the token is for in each
	// token request (RFC 8707), as an MCP server requires.
	Resource string
	// BasicAuth sends the client ID and secret with HTTP Basic (RFC 6749,
	// section 2.3.1) instead of in the form. A client without a secret
	// always sends its ID in the form.
	BasicAuth bool
}

// TokenError is an OAuth error response from a token endpoint, such as
// invalid_grant for a revoked or expired refresh token.
type TokenError struct {
	Code        string
	Description string
}

func (e *TokenError) Error() string {
	if e.Description == "" {
		return "token endpoint returned " + e.Code
	}
	return fmt.Sprintf("token endpoint returned %s: %s", e.Code, e.Description)
}

// StatusError is a token endpoint's answer whose body holds no token and
// no OAuth error, such as a server error page.
type StatusError struct {
	StatusCode int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("token endpoint returned status %d", e.StatusCode)
}

// Refresh exchanges the cached token's refresh token, or g.RefreshToken when
// cached has none, for a new access token. The returned token keeps the
// refresh token it was exchanged with unless the endpoint rotated it. A JSON
// response body with an error field is a *TokenError. Any other non-200
// response is a *StatusError, and a transport failure is a plain error.
func (g Grant) Refresh(ctx context.Context, cached *oauth2.Token) (*oauth2.Token, error) {
	refreshToken := g.RefreshToken
	if cached != nil && cached.RefreshToken != "" {
		refreshToken = cached.RefreshToken
	}
	token, err := g.request(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
	if err != nil {
		return nil, err
	}
	if token.RefreshToken == "" {
		token.RefreshToken = refreshToken
	}
	return token, nil
}

// ClientCredentials asks for an access token of the client itself, with
// the client credentials grant (RFC 6749, section 4.4). The token's scope
// extra holds the scopes the endpoint reports. It carries no refresh
// token, which the grant does not issue (section 4.4.3). Errors are as for
// Refresh.
func (g Grant) ClientCredentials(ctx context.Context) (*oauth2.Token, error) {
	token, err := g.request(ctx, url.Values{"grant_type": {"client_credentials"}})
	if err != nil {
		return nil, err
	}
	token.RefreshToken = ""
	return token, nil
}

// DeviceAuthorization is a device authorization response (RFC 8628,
// section 3.2).
type DeviceAuthorization struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	// ExpiresIn and Interval are in seconds, and zero when the response
	// names none.
	ExpiresIn int64
	Interval  int64
}

// DeviceAuthorize asks deviceURL for a device code for the client and its
// scopes (RFC 8628, section 3.1). An OAuth error is a *TokenError, and any
// other answer but HTTP 200, or a transport failure, is a plain error.
func (g Grant) DeviceAuthorize(ctx context.Context, deviceURL string) (*DeviceAuthorization, error) {
	form := url.Values{}
	if len(g.Scopes) > 0 {
		form.Set("scope", strings.Join(g.Scopes, " "))
	}
	status, data, err := g.post(ctx, deviceURL, form)
	if err != nil {
		return nil, fmt.Errorf("device authorization request failed: %w", err)
	}
	if e := oauthError(data); e != nil {
		return nil, e
	}
	var body struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		// VerificationURL is the name some servers use for
		// verification_uri.
		VerificationURL         string `json:"verification_url"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int64  `json:"expires_in"`
		Interval                int64  `json:"interval"`
	}
	if status != http.StatusOK || json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("device authorization endpoint returned status %d", status)
	}
	return &DeviceAuthorization{
		DeviceCode:              body.DeviceCode,
		UserCode:                body.UserCode,
		VerificationURI:         cmp.Or(body.VerificationURI, body.VerificationURL),
		VerificationURIComplete: body.VerificationURIComplete,
		ExpiresIn:               body.ExpiresIn,
		Interval:                body.Interval,
	}, nil
}

// DeviceCode asks once for the tokens of deviceCode, with the device
// authorization grant (RFC 8628, section 3.4). An authorization that the
// user has not finished fails with a *TokenError whose code is
// authorization_pending or slow_down. A response without an access token
// is a plain error, since it ends the authorization with nothing to use.
// Other errors are as for Refresh.
func (g Grant) DeviceCode(ctx context.Context, deviceCode string) (*oauth2.Token, error) {
	token, err := g.request(ctx, url.Values{
		"grant_type":  {deviceCodeGrantType},
		"device_code": {deviceCode},
	})
	if err == nil && token.AccessToken == "" {
		return nil, errors.New("token endpoint returned no access token")
	}
	return token, err
}

// Revoke revokes token at revokeURL (RFC 7009), naming its kind with hint,
// such as refresh_token. An endpoint's OAuth error is a *TokenError; any
// other answer but HTTP 200 is a plain error.
func (g Grant) Revoke(ctx context.Context, revokeURL, token, hint string) error {
	form := url.Values{"token": {token}}
	if hint != "" {
		form.Set("token_type_hint", hint)
	}
	status, data, err := g.post(ctx, revokeURL, form)
	if err != nil {
		return fmt.Errorf("revocation request failed: %w", err)
	}
	if status == http.StatusOK {
		return nil
	}
	if e := oauthError(data); e != nil {
		return e
	}
	return fmt.Errorf("revocation endpoint returned status %d", status)
}

// request posts form, with the client's credentials and scopes, to the
// token endpoint, and returns the token it grants.
func (g Grant) request(ctx context.Context, form url.Values) (*oauth2.Token, error) {
	if len(g.Scopes) > 0 {
		form.Set("scope", strings.Join(g.Scopes, " "))
	}
	if g.Resource != "" {
		form.Set("resource", g.Resource)
	}
	status, data, err := g.post(ctx, g.TokenURL, form)
	if err != nil {
		return nil, fmt.Errorf("token request failed: %w", err)
	}
	if e := oauthError(data); e != nil {
		return nil, e
	}
	var body struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		IDToken      string `json:"id_token"`
		// RefreshTokenExpiresIn is a number of seconds, as a JSON number
		// or a string.
		RefreshTokenExpiresIn any `json:"refresh_token_expires_in"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, &StatusError{StatusCode: status}
	}
	if status != http.StatusOK {
		return nil, &StatusError{StatusCode: status}
	}

	token := &oauth2.Token{
		AccessToken:  body.AccessToken,
		TokenType:    body.TokenType,
		RefreshToken: body.RefreshToken,
	}
	if body.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(min(body.ExpiresIn, maxExpiresIn)) * time.Second)
	}
	extra := map[string]any{}
	if body.Scope != "" {
		extra["scope"] = body.Scope
	}
	// An OpenID Connect server's ID token names the account that signed in.
	if body.IDToken != "" {
		extra["id_token"] = body.IDToken
	}
	if body.RefreshTokenExpiresIn != nil {
		extra["refresh_token_expires_in"] = body.RefreshTokenExpiresIn
	}
	if len(extra) > 0 {
		token = token.WithExtra(extra)
	}
	return token, nil
}

// post sends form to endpoint with the client's credentials, and returns
// the status and at most maxTokenResponse bytes of the body.
func (g Grant) post(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	basic := g.BasicAuth && g.ClientSecret != ""
	body := maps.Clone(form)
	if !basic {
		body.Set("client_id", g.ClientID)
		if g.ClientSecret != "" {
			body.Set("client_secret", g.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(g.ClientID), url.QueryEscape(g.ClientSecret))
	}
	resp, err := tokenHTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("read the response: %w", err)
	}
	return resp.StatusCode, data, nil
}

// oauthError returns the OAuth error that a JSON body holds, or nil.
func oauthError(data []byte) *TokenError {
	var body struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(data, &body) != nil || body.Error == "" {
		return nil
	}
	description, _, _ := strings.Cut(strings.TrimSpace(body.ErrorDescription), "\n")
	return &TokenError{Code: body.Error, Description: strings.TrimSpace(description)}
}
