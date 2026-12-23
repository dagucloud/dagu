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
	// Issuer names who issues the tokens of runs: "cloud" for Dagu Cloud,
	// "server" for the server itself, or the HTTPS URL that publishes the
	// server's keys. Empty leaves the choice to Dagu.
	Issuer string
	// PublicURL and CloudURL are public_url and license.cloud_url, which the
	// issuer follows from. Every service has them, since the coordinator and
	// a run's process sign tokens too. They are not validated: a value that
	// gives no issuer fails the token that needs one, not a service that
	// signs none.
	PublicURL string
	CloudURL  string
	// LicenseKey is license.key. Every service has it for the same reason: a
	// server whose key is not activated yet cannot choose its issuer.
	LicenseKey string
}

// validateIdentity validates the workload identity configuration. Its errors
// do not hold the issuer, which may hold a password.
func (c *Config) validateIdentity() error {
	issuer := c.Identity.Issuer
	switch issuer {
	case "", "cloud", "server":
		return nil
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(issuer, "?#") {
		return errors.New("identity.issuer must be cloud, server, or an HTTPS URL without user, query, and fragment")
	}
	return nil
}
