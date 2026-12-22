// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Each target gives the setup of its own settings, with the defaults of those
// it leaves out.
func TestForTarget(t *testing.T) {
	t.Parallel()
	trust := func(audience string, exists bool) setup.Trust {
		return setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: audience, ProviderExists: exists, LocalSteps: true}
	}
	identity := setup.AzureManagedIdentity{ResourceGroup: "plant", Name: "dagu-loader"}
	const serviceAccount = "loader@example-plant.iam.gserviceaccount.com"

	for _, tc := range []struct {
		name     string
		target   ir.IdentityTarget
		existing setup.Existing
		trust    setup.Trust
		want     generator
	}{
		{
			name: "AWS",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderAWS,
				AWS:      &ir.AWSIdentity{RoleARN: roleARN, Region: "ap-northeast-1"},
			},
			trust: trust(awsAudience, false),
			want:  aws(setup.AWSTarget{RoleARN: roleARN, Region: "ap-northeast-1"}),
		},
		{
			name: "AWSExistingProvider",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderAWS, Audience: "dagu", AWS: &ir.AWSIdentity{RoleARN: roleARN},
			},
			existing: setup.Existing{Provider: true},
			trust:    trust("dagu", true),
			want:     aws(setup.AWSTarget{RoleARN: roleARN}),
		},
		{
			name: "GCPExistingPool",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderGCP,
				GCP:      &ir.GCPIdentity{PoolProvider: poolProvider, ServiceAccount: serviceAccount, Project: "example-plant"},
			},
			existing: setup.Existing{Pool: true},
			trust:    trust(gcpAudience, false),
			want: gcp(setup.GCPTarget{
				PoolProvider: poolProvider, ServiceAccount: serviceAccount, Project: "example-plant", PoolExists: true,
			}),
		},
		{
			name: "AzureManagedIdentity",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderAzure,
				Azure:    &ir.AzureIdentity{TenantID: tenantID, ClientID: clientID},
			},
			existing: setup.Existing{ManagedIdentity: &identity},
			trust:    trust(azureAudience, false),
			want:     azure(managedIdentity(identity.ResourceGroup, identity.Name)),
		},
		{
			name: "VaultDefaultMount",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderVault, Audience: vaultAudience,
				Vault: &ir.VaultIdentity{Address: vaultAddress, Role: "dagu", Namespace: "admin"},
			},
			trust: trust(vaultAudience, false),
			want:  vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu", Namespace: "admin"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, err := tc.want(t, tc.trust)
			require.NoError(t, err)
			got, err := setup.For(tc.target, cloudIssuer, dagSubject, fixture(t, "jwks.json"), tc.existing)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestForUnusableTarget(t *testing.T) {
	t.Parallel()
	_, err := setup.For(ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "example"},
		cloudIssuer, dagSubject, nil, setup.Existing{})
	require.ErrorIs(t, err, setup.ErrNoSetup)

	_, err = setup.For(ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{}},
		cloudIssuer, dagSubject, nil, setup.Existing{})
	var setting *ir.IdentitySettingError
	require.ErrorAs(t, err, &setting)
	assert.Equal(t, "role_arn", setting.Setting)
}
