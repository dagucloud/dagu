// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// localhostName is the one hostname that counts as a loopback address.
const localhostName = "localhost"

// secretParams are query parameters that hold a credential, lowercased and
// without separators (see paramKey). An endpoint URL is shown to every
// manager and kept in clear, so it may carry none: the client secret has
// its own encrypted field.
var secretParams = []string{
	"clientsecret", "secret", "password", "token", "accesstoken", "refreshtoken", "apikey", "xapikey",
}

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

func holdsSecretParam(query url.Values) bool {
	for name := range query {
		if slices.Contains(secretParams, paramKey(name)) {
			return true
		}
	}
	return false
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

// isLoopback reports whether host is localhost or a loopback IP literal.
func isLoopback(host string) bool {
	if strings.EqualFold(host, localhostName) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
