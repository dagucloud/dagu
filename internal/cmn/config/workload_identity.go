// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

// workloadIdentitySwitchKey is the undocumented key that turns workload
// identity on.
const workloadIdentitySwitchKey = "experimental_workload_identity"

// IdentityConfig holds what the issuer of the server's workload identities
// follows from (Spec 116). Every service has it, since the coordinator and a
// run's process sign tokens too.
type IdentityConfig struct {
	// CloudURL is license.cloud_url. It is not validated: a value that gives no
	// issuer fails the token that needs one, not a service that signs none.
	CloudURL string
	// LicenseKey is license.key. A server whose key is not activated yet is not
	// connected to Dagu Cloud.
	LicenseKey string
}
