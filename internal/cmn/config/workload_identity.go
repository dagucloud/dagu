// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"errors"
	"net/url"
	"strings"
)

// workloadIdentitySwitchKey is the undocumented key that turns workload
// identity on.
const workloadIdentitySwitchKey = "experimental_workload_identity"

// IdentityConfig holds the configuration of workload identities (Spec 116).
type IdentityConfig struct {
	// Issuer names who issues the tokens of runs: IdentityIssuerCloud,
	// IdentityIssuerServer, or the HTTPS URL that publishes the server's
	// keys. Empty leaves the choice to Dagu.
	Issuer string
}

const (
	// IdentityIssuerCloud is the issuer that Dagu Cloud hosts for a licensed
	// server.
	IdentityIssuerCloud = "cloud"
	// IdentityIssuerServer is the server itself, at its public URL.
	IdentityIssuerServer = "server"
)

// validateIdentity validates the workload identity configuration. An issuer
// URL is compared as text in every trust policy, so it is refused, not
// normalized, when it could be written in another way.
func (c *Config) validateIdentity() error {
	switch c.Identity.Issuer {
	case "", IdentityIssuerCloud, IdentityIssuerServer:
		return nil
	}
	u, err := url.Parse(c.Identity.Issuer)
	if err != nil || !strings.HasPrefix(c.Identity.Issuer, "https://") || u.Hostname() == "" ||
		strings.ContainsAny(c.Identity.Issuer, "?#@ ") || strings.HasSuffix(c.Identity.Issuer, "/") {
		return errors.New("identity.issuer must be cloud, server, or an HTTPS URL without a user name, query, fragment, or trailing slash")
	}
	return nil
}
