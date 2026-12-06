// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"slices"

	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
)

//nolint:gosec // A fixed provider endpoint, not a credential.
const googleTokenURL = "https://oauth2.googleapis.com/token"

// providerOrder lists the providers people are offered, in order.
// ProviderModel is not offered yet, since the list does not describe its
// presets.
var providerOrder = []Provider{ProviderGoogle, ProviderMicrosoft, ProviderMCP, ProviderOAuth2}

// traits are what sets one provider's connections apart, so that callers
// ask for a trait instead of naming providers. A new provider adds its
// row here, its presets, and its connect provider.
type traits struct {
	// label names the provider to people.
	label string
	// tokenURL returns the provider's own token endpoint for a tenant. It
	// is nil when each app names its endpoints.
	tokenURL func(tenant string) string
	// presets: a connection's services are presets compiled into the
	// binary.
	presets bool
	// tokenPerResource: each access token serves one resource, which a
	// service's preset selects.
	tokenPerResource bool
	// resourceBound: every token serves the connection's Resource alone,
	// and every token request names it (RFC 8707).
	resourceBound bool
	// refreshScopes: a refresh sends the granted scopes, with
	// offline_access.
	refreshScopes bool
	// agentFlag: calling a preset's MCP server for a signed-in account
	// needs an app with Agent set.
	agentFlag bool
	// modelKey: a connection holds a model API key, which only model steps
	// use, and no token.
	modelKey bool
}

var providerTraits = map[Provider]traits{
	ProviderGoogle: {
		label:     "Google",
		tokenURL:  func(string) string { return googleTokenURL },
		presets:   true,
		agentFlag: true,
	},
	ProviderMicrosoft: {
		label:            "Microsoft",
		tokenURL:         oauthrefresh.MicrosoftTokenURL,
		presets:          true,
		tokenPerResource: true,
		refreshScopes:    true,
	},
	ProviderMCP: {
		label:         "MCP",
		resourceBound: true,
	},
	ProviderOAuth2: {
		label: "OAuth2",
	},
	ProviderModel: {
		label:    "Model API",
		modelKey: true,
	},
}

// Providers returns the providers people are offered, in order.
func Providers() []Provider {
	return slices.Clone(providerOrder)
}

// Label returns the name people know p by, such as Microsoft.
func (p Provider) Label() string {
	return providerTraits[p].label
}

// usesPresets reports whether the services of p's connections are presets
// compiled into the binary.
func (p Provider) usesPresets() bool {
	return providerTraits[p].presets
}

// TokenPerResource reports whether each access token of p serves one
// resource, which a service's preset selects.
func (p Provider) TokenPerResource() bool {
	return providerTraits[p].tokenPerResource
}

// ResourceBound reports whether every token of p serves its connection's
// Resource alone, so every token request names it.
func (p Provider) ResourceBound() bool {
	return providerTraits[p].resourceBound
}

// RefreshSendsScopes reports whether a refresh at p sends the granted
// scopes, with offline_access.
func (p Provider) RefreshSendsScopes() bool {
	return providerTraits[p].refreshScopes
}

// HoldsModelKey reports whether p's connections hold a model API key,
// which only model steps use, and no token.
func (p Provider) HoldsModelKey() bool {
	return providerTraits[p].modelKey
}

// needsAgentFlag reports whether calling a preset's MCP server of p for a
// signed-in account needs an app with Agent set.
func (p Provider) needsAgentFlag() bool {
	return providerTraits[p].agentFlag
}

// TokenEndpoint returns the token URL of a's client: its provider's own,
// for a's tenant, or the one a names. It is "" when a names none.
func (a *App) TokenEndpoint() string {
	if tokenURL := providerTraits[a.Provider].tokenURL; tokenURL != nil {
		return tokenURL(a.Tenant)
	}
	return a.TokenURL()
}
