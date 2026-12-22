// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import "slices"

//nolint:gosec // A fixed provider endpoint, not a credential.
const googleTokenURL = "https://oauth2.googleapis.com/token"

// providerOrder lists the providers people are offered, in order.
var providerOrder = []Provider{
	ProviderGoogle, ProviderMCP, ProviderOAuth2, ProviderModel,
	ProviderAWS, ProviderGCP, ProviderAzure, ProviderVault, ProviderOIDC,
}

// traits are what sets one provider's connections apart, so that callers
// ask for a trait instead of naming providers. A new provider adds its
// row here, its presets, and its connect provider.
type traits struct {
	// tokenURL is the provider's own token endpoint. It is empty when each
	// app names its endpoints.
	tokenURL string
	// presets: a connection's services are presets compiled into the
	// binary.
	presets bool
	// resourceBound: every token serves the connection's Resource alone,
	// and every token request names it (RFC 8707).
	resourceBound bool
	// agentFlag: calling a preset's MCP server for a signed-in account
	// needs an app with Agent set.
	agentFlag bool
	// modelKey: a connection holds a model API key, which only model steps
	// use, and no token.
	modelKey bool
	// cloudHeld: Dagu Cloud holds every connection and hands out its
	// tokens, so a connection has no app and no grant.
	cloudHeld bool
	// workloadIdentity: a connection names a target that trusts the tokens
	// this server signs (RFC 043). It has no app, credential, or token
	// state, and only the key identity uses it.
	workloadIdentity bool
}

var providerTraits = map[Provider]traits{
	ProviderGoogle: {
		tokenURL:  googleTokenURL,
		presets:   true,
		agentFlag: true,
	},
	ProviderMCP: {
		resourceBound: true,
	},
	ProviderOAuth2: {},
	ProviderModel: {
		modelKey: true,
	},
	ProviderGitHub: {
		presets:   true,
		cloudHeld: true,
	},
	ProviderAWS:   {workloadIdentity: true},
	ProviderGCP:   {workloadIdentity: true},
	ProviderAzure: {workloadIdentity: true},
	ProviderVault: {workloadIdentity: true},
	ProviderOIDC:  {workloadIdentity: true},
}

// Providers returns the providers people are offered, in order.
func Providers() []Provider {
	return slices.Clone(providerOrder)
}

// Known reports whether p is a provider of this build. A stored record
// may name another, which no connection of this build serves.
func (p Provider) Known() bool {
	_, ok := providerTraits[p]
	return ok
}

// usesPresets reports whether the services of p's connections are presets
// compiled into the binary.
func (p Provider) usesPresets() bool {
	return providerTraits[p].presets
}

// ResourceBound reports whether every token of p serves its connection's
// Resource alone, so every token request names it.
func (p Provider) ResourceBound() bool {
	return providerTraits[p].resourceBound
}

// HoldsModelKey reports whether p's connections hold a model API key,
// which only model steps use, and no token.
func (p Provider) HoldsModelKey() bool {
	return providerTraits[p].modelKey
}

// CloudHeld reports whether Dagu Cloud holds every connection of p and
// hands out its tokens.
func (p Provider) CloudHeld() bool {
	return providerTraits[p].cloudHeld
}

// WorkloadIdentity reports whether p's connections are identity
// connections: each names a target that trusts the tokens this server
// signs, holds no credential, and serves only the key identity.
func (p Provider) WorkloadIdentity() bool {
	return providerTraits[p].workloadIdentity
}

// NoToken returns why no consumer gets a token of a connection of p, or
// nil when its connections have tokens: ErrModelConnection for a model
// connection, and ErrIdentityConnection for an identity connection.
func (p Provider) NoToken() error {
	switch {
	case p.HoldsModelKey():
		return ErrModelConnection
	case p.WorkloadIdentity():
		return ErrIdentityConnection
	}
	return nil
}

// needsAgentFlag reports whether calling a preset's MCP server of p for a
// signed-in account needs an app with Agent set.
func (p Provider) needsAgentFlag() bool {
	return providerTraits[p].agentFlag
}

// TokenEndpoint returns the token URL of a's client: its provider's own,
// or the one a names. It is "" when a names none.
func (a *App) TokenEndpoint() string {
	if tokenURL := providerTraits[a.Provider].tokenURL; tokenURL != "" {
		return tokenURL
	}
	return a.TokenURL()
}
