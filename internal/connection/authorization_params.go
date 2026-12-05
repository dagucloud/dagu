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

// reservedAuthorizationParams are the parameters that the connect flow
// sets, and those that would change where the code goes, how the client
// authenticates, or which request the server reads.
var reservedAuthorizationParams = []string{
	"client_assertion",
	"client_assertion_type",
	"client_id",
	"client_secret",
	"code",
	"code_challenge",
	"code_challenge_method",
	"code_verifier",
	"grant_type",
	"redirect_uri",
	"request",
	"request_uri",
	"resource",
	"response_mode",
	"response_type",
	"scope",
	"state",
}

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

// validateAuthorizeQuery refuses an authorize URL whose query names a
// reserved parameter, which the request would then send twice.
func validateAuthorizeQuery(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return nil // validateEndpointURL reports it.
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil // validateEndpointURL reports it.
	}
	for name := range query {
		if reservedAuthorizationParam(name) {
			return invalidf("authorize URL: its query names %q, which Dagu sets or protects", name)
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
