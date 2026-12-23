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

// Existing is what the admin's cloud holds before the setup. Neither an
// identity nor the server tells, so a caller asks the admin.
type Existing struct {
	// Provider is Trust.ProviderExists.
	Provider bool
	// Pool is GCPTarget.PoolExists.
	Pool bool
	// ManagedIdentity locates the managed identity that the client ID of an
	// azure target belongs to. It is nil for an application.
	ManagedIdentity *AzureManagedIdentity
}

// publishedTemplateURL is the S3 URL of the published CloudFormation template
// of this version. No quick-create link is made while it is empty.
const publishedTemplateURL = ""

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
func For(target ir.IdentityTarget, issuer, subject string, jwks []byte, existing Existing) (*Setup, error) {
	if err := target.Validate(); err != nil {
		return nil, err
	}
	target = target.WithDefaults()
	trust := Trust{
		Issuer:         issuer,
		Subject:        subject,
		Audience:       target.Audience,
		ProviderExists: existing.Provider,
		// A DAG chooses the server's host for its steps with
		// worker_selector: local, whatever the server's default is.
		LocalSteps: true,
	}
	switch target.Provider {
	case ir.IdentityProviderAWS:
		return AWS(trust, AWSTarget{
			RoleARN:     target.AWS.RoleARN,
			Region:      target.AWS.Region,
			TemplateURL: publishedTemplateURL,
		})
	case ir.IdentityProviderGCP:
		return GCP(trust, GCPTarget{
			PoolProvider:   target.GCP.PoolProvider,
			ServiceAccount: target.GCP.ServiceAccount,
			Project:        target.GCP.Project,
			PoolExists:     existing.Pool,
		}, jwks)
	case ir.IdentityProviderAzure:
		return Azure(trust, AzureTarget{
			TenantID:        target.Azure.TenantID,
			ClientID:        target.Azure.ClientID,
			ManagedIdentity: existing.ManagedIdentity,
		})
	case ir.IdentityProviderVault:
		return Vault(trust, VaultTarget{
			Address:   target.Vault.Address,
			Mount:     target.Vault.Mount,
			Role:      target.Vault.Role,
			Namespace: target.Vault.Namespace,
		}, jwks)
	case ir.IdentityProviderOIDC:
	}
	return nil, ErrNoSetup
}
