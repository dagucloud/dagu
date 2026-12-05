// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// Bounds of an app's authorization parameters, which every authorization
// URL of the app carries.
const (
	maxAuthorizationParams     = 16
	maxAuthorizationParamKey   = 64
	maxAuthorizationParamValue = 512
)

// signInParams are the parameters that an oauth2 app's authorization
// request sets itself.
var signInParams = []string{
	"client_id",
	"code_challenge",
	"code_challenge_method",
	"redirect_uri",
	"response_type",
	"scope",
	"state",
}

// reservedAuthorizationParams are signInParams and those that would
// change where the code goes, how the client authenticates, or which
// request the server reads. An oauth2 app's requests never set resource,
// so its parameters may.
var reservedAuthorizationParams = append(slices.Clone(signInParams),
	"client_assertion",
	"client_assertion_type",
	"client_secret",
	"code",
	"code_verifier",
	"grant_type",
	"request",
	"request_uri",
	"response_mode",
)

// validateAuthorizationParams refuses a reserved name, in any case, a name
// that holds a credential, as an endpoint URL's query may not, and
// parameters past the bounds. The values are shown in the app and in
// every sign-in link, so none may be a secret.
func validateAuthorizationParams(params map[string]string) error {
	if len(params) > maxAuthorizationParams {
		return invalidf("an app has at most %d authorization parameters, not %d", maxAuthorizationParams, len(params))
	}
	for key, value := range params {
		switch {
		case key == "" || len(key) > maxAuthorizationParamKey || strings.ContainsFunc(key, notParamNameRune):
			return invalidf("authorization parameter %q: a name has 1 to %d bytes, without spaces, control characters, '=', or '&'", key, maxAuthorizationParamKey)
		case reservedAuthorizationParam(key):
			return invalidf("authorization parameter %q is one that Dagu sets or protects (%s)", key, strings.Join(reservedAuthorizationParams, ", "))
		case secretParamName(key):
			return invalidf("authorization parameter %q names a credential, which an authorization URL must not carry", key)
		case value == "" || len(value) > maxAuthorizationParamValue || strings.ContainsFunc(value, unicode.IsControl):
			return invalidf("authorization parameter %q: a value has 1 to %d bytes, without control characters", key, maxAuthorizationParamValue)
		}
	}
	return nil
}

// CheckAuthorizeQuery reports, with ErrInvalid, an oauth2 app whose
// authorize URL query names a parameter that the authorization request
// sets itself, which the request would then send twice. Call it when the
// URL is set; a stored app is never refused for it.
func (a *App) CheckAuthorizeQuery() error {
	if a.Provider != ProviderOAuth2 || a.Endpoints == nil {
		return nil
	}
	u, err := url.Parse(a.Endpoints.Authorize)
	if err != nil {
		return nil // Validate reports it.
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil // Validate reports it.
	}
	for name := range query {
		if slices.Contains(signInParams, strings.ToLower(name)) {
			return invalidf("authorize URL: its query names %q, which the sign-in request sets itself", name)
		}
	}
	return nil
}

func reservedAuthorizationParam(name string) bool {
	return slices.Contains(reservedAuthorizationParams, strings.ToLower(name))
}

func notParamNameRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || r == '=' || r == '&'
}
