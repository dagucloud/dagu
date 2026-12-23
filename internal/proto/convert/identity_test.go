// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

func TestIdentityTargetRoundTrip(t *testing.T) {
	t.Parallel()
	for _, target := range []ir.IdentityTarget{
		{
			Provider: ir.IdentityProviderAWS, Scope: ir.IdentityScopeServer, Audience: "sts.amazonaws.com",
			AWS: &ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:role/dagu-backup", Region: "us-east-1"},
		},
		{
			Provider: ir.IdentityProviderGCP,
			GCP: &ir.GCPIdentity{
				PoolProvider:   "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka",
				ServiceAccount: "loader@example-plant.iam.gserviceaccount.com",
				Project:        "example-plant",
			},
		},
		{
			Provider: ir.IdentityProviderAzure, Scope: ir.IdentityScopeNamespace,
			Azure: &ir.AzureIdentity{
				TenantID: "example.onmicrosoft.com", ClientID: "11111111-2222-3333-4444-555555555555",
				AuthorityHost: "https://login.example.com",
			},
		},
		{
			Provider: ir.IdentityProviderVault, Audience: "vault",
			Vault: &ir.VaultIdentity{
				Address: "https://vault.example.com", Role: "dagu", Mount: "jwt/dagu", Namespace: "ops", CACert: "/etc/ssl/vault.pem",
			},
		},
		{Provider: ir.IdentityProviderOIDC, Scope: ir.IdentityScopeDAG, Audience: "https://example.com"},
	} {
		t.Run(string(target.Provider), func(t *testing.T) {
			t.Parallel()
			got, err := convert.ProtoToIdentityTarget(convert.IdentityTargetToProto(target))
			require.NoError(t, err)
			assert.Equal(t, target, got)
		})
	}
}

// A worker must not act on settings that it does not understand.
func TestIdentityTargetUnknownProvider(t *testing.T) {
	t.Parallel()
	_, err := convert.ProtoToIdentityTarget(&coordinatorv1.IdentityTarget{Provider: "later"})
	require.ErrorContains(t, err, `unknown identity provider "later"`)
}
