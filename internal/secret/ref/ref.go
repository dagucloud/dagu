// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package ref defines references to external secrets.
package ref

// ProviderConnection is the provider that exports a connection's access
// token. Its key is the connection's name.
const ProviderConnection = "connection"

// IdentityNone is the value of Ref.Identity that reads the secret with the
// credentials of the Dagu process.
const IdentityNone = "none"

// Ref identifies a secret that is resolved at DAG execution time.
type Ref struct {
	// Name is the environment variable name to set.
	Name string `json:"name"`
	// Ref is the workspace-local registry reference for a managed secret.
	Ref string `json:"ref,omitempty"`
	// Provider identifies the secret backend.
	Provider string `json:"provider,omitempty"`
	// Key is the provider-specific identifier for a direct provider reference.
	Key string `json:"key,omitempty"`
	// Options contains provider-specific configuration.
	Options map[string]string `json:"options,omitempty"`
	// Identity is the identity connection that reads the secret (Spec 116),
	// or IdentityNone. Empty means the identity that the DAG has for Provider,
	// if any.
	Identity string `json:"identity,omitempty"`
}
