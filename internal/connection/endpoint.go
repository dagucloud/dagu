// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// localhostName is the one hostname that counts as a loopback address.
const localhostName = "localhost"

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
			return invalidf("%s URL %q: %v", endpoint.name, endpoint.url, err)
		}
	}
	return nil
}

func validateEndpointURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return err
	case u.Host == "" || u.Hostname() == "":
		return errors.New("it names no host")
	case u.User != nil:
		return errors.New("it holds credentials")
	case u.Fragment != "":
		return errors.New("it has a fragment")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	}
	return errors.New("it must be HTTPS, or plain HTTP to a loopback address")
}

// isLoopback reports whether host is localhost or a loopback IP literal.
func isLoopback(host string) bool {
	if strings.EqualFold(host, localhostName) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
