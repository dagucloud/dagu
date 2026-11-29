// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// localhostName is the one hostname that counts as a loopback address.
const localhostName = "localhost"

// secretParams are query parameters that hold a credential. An endpoint URL
// is shown to every manager and kept in clear, so it may carry none: the
// client secret has its own encrypted field.
var secretParams = []string{
	"client_secret", "secret", "password", "access_token", "refresh_token", "api_key", "apikey",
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
	case holdsSecretParam(u.Query()):
		return errors.New("it holds a credential in its query; give the client secret in its own field")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	}
	return errors.New("it must be HTTPS, or plain HTTP to a loopback address")
}

func holdsSecretParam(query url.Values) bool {
	for name := range query {
		if slices.Contains(secretParams, strings.ToLower(name)) {
			return true
		}
	}
	return false
}

// isLoopback reports whether host is localhost or a loopback IP literal.
func isLoopback(host string) bool {
	if strings.EqualFold(host, localhostName) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
