// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// localhostName is the one hostname that counts as a loopback address.
const localhostName = "localhost"

// An endpoint URL is shown to every manager and kept in clear, so its query
// may carry no credential: the client secret has its own encrypted field.
// Names are compared in paramKey's form.
var (
	// secretSuffixes end the names of parameters that hold a credential,
	// such as client_secret, auth_token, or subscription-key.
	secretSuffixes = []string{"secret", "token", "password", "key"}
	// secretParams hold a credential without such an ending, such as the
	// signature of an Azure shared access signature.
	secretParams = []string{"sig"}
)

// validate reports whether each URL of e, which an admin entered, is
// HTTPS, or plain HTTP to a loopback address.
func (e *Endpoints) validate() error {
	if e == nil {
		return nil
	}
	for _, endpoint := range []struct{ name, url string }{
		{"authorize", e.Authorize},
		{"token", e.Token},
		{"revoke", e.Revoke},
		{"device", e.Device},
		{"issuer", e.Issuer},
	} {
		if endpoint.url == "" {
			continue
		}
		if err := validateEndpointURL(endpoint.url); err != nil {
			// The URL is left out, since it may hold a credential.
			return invalidf("%s URL: %v", endpoint.name, err)
		}
	}
	return nil
}

func validateEndpointURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("it is not a URL")
	case u.Host == "" || u.Hostname() == "":
		return errors.New("it names no host")
	case u.User != nil:
		return errors.New("it holds credentials")
	case u.Fragment != "":
		return errors.New("it has a fragment")
	}
	// u.Query drops a malformed pair, which could then hide a credential.
	query, err := url.ParseQuery(u.RawQuery)
	switch {
	case err != nil:
		return errors.New("its query is malformed")
	case holdsSecretParam(query):
		return errors.New("it holds a credential in its query; remove it, and give a client secret in its own field")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	}
	return errors.New("it must be HTTPS, or plain HTTP to a loopback address")
}

// validateCallbackURI reports whether raw is a localhost callback that the
// server can listen at: plain HTTP to a loopback address, without
// credentials, a query, or a fragment.
func validateCallbackURI(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("it is not a URL")
	case u.Scheme == "https":
		return errors.New("HTTPS callbacks are not supported")
	case u.Scheme != "http" || !isLoopback(u.Hostname()):
		return errors.New("it must be plain HTTP to a loopback address")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return errors.New("it must have no credentials, query, or fragment")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return errors.New("its port is not valid")
		}
	}
	return nil
}

func holdsSecretParam(query url.Values) bool {
	for name := range query {
		if secretParamName(name) {
			return true
		}
	}
	return false
}

// secretParamName reports whether a parameter called name holds a
// credential.
func secretParamName(name string) bool {
	key := paramKey(name)
	return slices.Contains(secretParams, key) ||
		slices.ContainsFunc(secretSuffixes, func(s string) bool { return strings.HasSuffix(key, s) })
}

// paramKey returns name lowercased and without separators, so spellings
// such as client_secret, clientSecret, and client-secret compare equal.
func paramKey(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r == '.' {
			return -1
		}
		return unicode.ToLower(r)
	}, name)
}

// CanonicalResource returns the canonical URL of the MCP server at raw, as
// RFC 8707 and the MCP authorization spec name a resource: HTTPS, with its
// scheme and host in lower case, without the default port, a fragment, or
// a path of only "/". It fails with ErrInvalid for a URL that is not
// HTTPS or that holds a credential, since the URL is kept in clear.
func CanonicalResource(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if err := validateEndpointURL(raw); err != nil {
		return "", invalidf("MCP server URL: %v", err)
	}
	u, _ := url.Parse(raw)
	if !strings.EqualFold(u.Scheme, "https") {
		return "", invalidf("MCP server URL: it must be HTTPS, since a token is sent only over HTTPS")
	}
	canonicalizeHTTPS(u)
	return u.String(), nil
}

// canonicalizeHTTPS puts u, an HTTPS URL, in the canonical form of an MCP
// server's URL: its scheme and host in lower case, without the default
// port or a path of only "/".
func canonicalizeHTTPS(u *url.URL) {
	u.Scheme = "https"
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && port != httpsPort {
		host += ":" + port
	}
	u.Host = host
	if u.Path == "/" {
		u.Path, u.RawPath = "", ""
	}
}

// isLoopback reports whether host is localhost or a loopback IP literal.
func isLoopback(host string) bool {
	if strings.EqualFold(host, localhostName) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
