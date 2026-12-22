// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

func TestRequiredTrust(t *testing.T) {
	t.Parallel()
	const pool = "projects/123/locations/global/workloadIdentityPools/dagu"
	issuer, subject := publicURL+"/oidc", "server:"+serverID+":namespace:ops"
	direct := &ir.GCPIdentity{PoolProvider: pool + "/providers/osaka"}
	impersonating := &ir.GCPIdentity{PoolProvider: direct.PoolProvider, ServiceAccount: "loader@example-plant.iam.gserviceaccount.com"}
	minter := identity.NewMinter(&identitytest.KeyStore{}, identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)})

	for name, tt := range map[string]struct {
		target ir.IdentityTarget
		want   []string
	}{
		"AWS": {awsTarget(), []string{
			"role/etl", "the IAM OIDC provider dagu.example.com/base/oidc",
			`{"StringEquals":{"dagu.example.com/base/oidc:aud":"sts.amazonaws.com","dagu.example.com/base/oidc:sub":"` + subject + `"}}`,
		}},
		"GCP": {ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: direct}, []string{
			issuer, "https://iam.googleapis.com/" + direct.PoolProvider, "an IAM policy must give a role",
			"principal://iam.googleapis.com/" + pool + "/subject/" + subject + ".",
		}},
		"GCPServiceAccount": {ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: impersonating}, []string{
			impersonating.ServiceAccount + " must give roles/iam.workloadIdentityUser",
		}},
		"Azure": {ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "contoso.example", ClientID: "client"}}, []string{
			"identity client", issuer, subject, "api://AzureADTokenExchange",
		}},
		"Vault": {ir.IdentityTarget{Provider: ir.IdentityProviderVault, Vault: &ir.VaultIdentity{Role: "etl"}, Audience: "vault"}, []string{
			"at jwt", issuer, "role etl", "bound_subject " + subject, "vault among its bound_audiences",
		}},
		"OIDC": {ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"}, []string{
			"iss " + issuer, "sub " + subject, "aud https://api.example",
		}},
	} {
		req := stepRequest()
		req.Target, req.Target.Scope = tt.target, ir.IdentityScopeNamespace
		token, err := minter.Mint(t.Context(), req)
		require.NoError(t, err, name)
		trust := token.RequiredTrust()
		for _, want := range tt.want {
			assert.Contains(t, trust, want, name)
		}
		assert.NotContains(t, trust, token.Value, name)
	}
}
