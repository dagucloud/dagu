// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RequiredTrust says, for a person who sets up t's target, what the provider
// must hold to accept t. It is one sentence without the token.
func (t *Token) RequiredTrust() string {
	switch target := t.Target; target.Provider {
	case ir.IdentityProviderAWS:
		// IAM names an issuer without its scheme.
		issuer := strings.TrimPrefix(t.Issuer, "https://")
		return fmt.Sprintf("The trust policy of %s must accept the IAM OIDC provider %s on the condition %s.",
			target.AWS.RoleARN, issuer, iamCondition(map[string]string{issuer + ":sub": t.Subject, issuer + ":aud": t.Audience}))
	case ir.IdentityProviderGCP:
		pool, _, _ := strings.Cut(target.GCP.PoolProvider, "/providers/")
		grant := "an IAM policy must give a role"
		if account := target.GCP.ServiceAccount; account != "" {
			grant = "the service account " + account + " must give roles/iam.workloadIdentityUser"
		}
		return fmt.Sprintf("The provider %s must accept the issuer %s and the audience %s and map google.subject to assertion.sub, and %s to principal://iam.googleapis.com/%s/subject/%s.",
			target.GCP.PoolProvider, t.Issuer, t.Audience, grant, pool, t.Subject)
	case ir.IdentityProviderAzure:
		return fmt.Sprintf("The application or managed identity %s must have a federated credential with exactly the issuer %s, the subject %s, and the audience %s.",
			target.Azure.ClientID, t.Issuer, t.Subject, t.Audience)
	case ir.IdentityProviderVault:
		return fmt.Sprintf("The auth method at %s must accept the issuer %s, and its role %s must have the bound_subject %s and %s among its bound_audiences.",
			target.Vault.Mount, t.Issuer, target.Vault.Role, t.Subject, t.Audience)
	case ir.IdentityProviderOIDC:
	}
	return fmt.Sprintf("The relying party must require the iss %s, the sub %s, and the aud %s.", t.Issuer, t.Subject, t.Audience)
}

// iamCondition returns the condition of an IAM policy that requires each key to
// equal its value.
func iamCondition(equal map[string]string) string {
	var condition strings.Builder
	encoder := json.NewEncoder(&condition)
	// A person reads the condition, so it has no HTML escapes.
	encoder.SetEscapeHTML(false)
	// Strings always encode.
	_ = encoder.Encode(map[string]any{"StringEquals": equal})
	return strings.TrimSpace(condition.String())
}
