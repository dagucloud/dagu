// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"errors"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ErrNoSetup reports an identity of the provider oidc. Dagu does not know how
// that relying party states whose tokens it accepts.
var ErrNoSetup = errors.New("the provider oidc has no setup: its relying party must pin the iss, sub, and aud of the token itself")

// HoldsKeys reports whether the setup of provider holds the server's public
// keys, so that it must be made again once they change. Every other provider
// reads them at the issuer.
func HoldsKeys(provider ir.IdentityProvider) bool {
	return provider == ir.IdentityProviderGCP || provider == ir.IdentityProviderVault
}

// For returns the setup that makes target accept the tokens of issuer with
// subject, and target's audience. jwks is the JSON Web Key Set that the server
// publishes, for a provider whose setup HoldsKeys. What target leaves out has
// its default.
//
// A target that is not valid fails as its Validate does, and one of the
// provider oidc fails with ErrNoSetup.
func For(target ir.IdentityTarget, issuer, subject string, jwks []byte) (*Setup, error) {
	if err := target.Validate(); err != nil {
		return nil, err
	}
	target = target.WithDefaults()
	t := trust{Issuer: issuer, Subject: subject, Audience: target.Audience}
	switch target.Provider {
	case ir.IdentityProviderAWS:
		return aws(t, *target.AWS)
	case ir.IdentityProviderGCP:
		return gcp(t, *target.GCP, jwks)
	case ir.IdentityProviderAzure:
		return azure(t, *target.Azure)
	case ir.IdentityProviderVault:
		return vault(t, *target.Vault, jwks)
	case ir.IdentityProviderOIDC:
	}
	return nil, ErrNoSetup
}
