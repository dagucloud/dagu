// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

const (
	testRoleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	testPoolProvider = "projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka"
	testClientID     = "11111111-2222-3333-4444-555555555555"
)

func TestIdentityTargetWithDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		target       ir.IdentityTarget
		wantScope    ir.IdentityScope
		wantAudience string
	}{
		{
			name:         "AWS",
			target:       ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: testRoleARN}},
			wantScope:    ir.IdentityScopeDAG,
			wantAudience: "sts.amazonaws.com",
		},
		{
			name:         "GCP",
			target:       ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: testPoolProvider}},
			wantScope:    ir.IdentityScopeDAG,
			wantAudience: "https://iam.googleapis.com/" + testPoolProvider,
		},
		{
			name:         "Azure",
			target:       ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "contoso.example", ClientID: testClientID}},
			wantScope:    ir.IdentityScopeNamespace,
			wantAudience: "api://AzureADTokenExchange",
		},
		{
			name:         "OIDC",
			target:       ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"},
			wantScope:    ir.IdentityScopeDAG,
			wantAudience: "https://api.example",
		},
		{
			name: "SetValuesStay",
			target: ir.IdentityTarget{
				Provider: ir.IdentityProviderAzure,
				Azure:    &ir.AzureIdentity{TenantID: "contoso.example", ClientID: testClientID},
				Scope:    ir.IdentityScopeDAG, Audience: "api://custom",
			},
			wantScope:    ir.IdentityScopeDAG,
			wantAudience: "api://custom",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, tt.target.Validate())
			got := tt.target.WithDefaults()
			assert.Equal(t, tt.wantScope, got.Scope)
			assert.Equal(t, tt.wantAudience, got.Audience)
			assert.NoError(t, got.Validate())
		})
	}

	t.Run("VaultMount", func(t *testing.T) {
		t.Parallel()
		target := ir.IdentityTarget{
			Provider: ir.IdentityProviderVault,
			Vault:    &ir.VaultIdentity{Address: "https://vault.example:8200", Role: "etl"},
			Audience: "vault",
		}
		assert.Equal(t, "jwt", target.WithDefaults().Vault.Mount)
		assert.Empty(t, target.Vault.Mount, "the original target must not change")
	})
}

func TestIdentityTargetValidate(t *testing.T) {
	t.Parallel()

	aws := func(settings ir.AWSIdentity) ir.IdentityTarget {
		return ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &settings}
	}
	gcp := func(settings ir.GCPIdentity) ir.IdentityTarget {
		return ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &settings}
	}
	azure := func(settings ir.AzureIdentity) ir.IdentityTarget {
		return ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &settings}
	}
	vault := func(settings ir.VaultIdentity) ir.IdentityTarget {
		return ir.IdentityTarget{Provider: ir.IdentityProviderVault, Vault: &settings, Audience: "vault"}
	}

	tests := []struct {
		name   string
		target ir.IdentityTarget
		// wantErr is part of the error, or empty for a valid target.
		wantErr string
	}{
		{name: "AWSAllSettings", target: aws(ir.AWSIdentity{RoleARN: "arn:aws-us-gov:iam::111122223333:role/teams/data/etl", Region: "us-gov-west-1"})},
		{name: "AWSNoRole", target: aws(ir.AWSIdentity{}), wantErr: "role_arn is required"},
		{name: "AWSUserARN", target: aws(ir.AWSIdentity{RoleARN: "arn:aws:iam::111122223333:user/etl"}), wantErr: "role_arn"},
		{name: "AWSRegion", target: aws(ir.AWSIdentity{RoleARN: testRoleARN, Region: "US East"}), wantErr: "region"},
		{name: "Reference", target: aws(ir.AWSIdentity{RoleARN: "${ROLE_ARN}"}), wantErr: "role_arn must be a literal value"},

		{name: "GCPAllSettings", target: gcp(ir.GCPIdentity{
			PoolProvider: testPoolProvider, ServiceAccount: "loader@example-plant.iam.gserviceaccount.com", Project: "example.com:plant",
		})},
		{name: "GCPNoPoolProvider", target: gcp(ir.GCPIdentity{Project: "example-plant"}), wantErr: "pool_provider is required"},
		// Google's token exchange takes only the project's number.
		{name: "GCPProjectID", target: gcp(ir.GCPIdentity{
			PoolProvider: "projects/example-plant/locations/global/workloadIdentityPools/dagu/providers/osaka",
		}), wantErr: "the number of the project"},
		{name: "GCPServiceAccount", target: gcp(ir.GCPIdentity{PoolProvider: testPoolProvider, ServiceAccount: "loader"}), wantErr: "service_account"},

		{name: "AzureAllSettings", target: azure(ir.AzureIdentity{TenantID: testClientID, ClientID: testClientID, AuthorityHost: "https://login.microsoftonline.us/"})},
		{name: "AzureNoTenant", target: azure(ir.AzureIdentity{ClientID: testClientID}), wantErr: "tenant_id is required"},
		{name: "AzureNoClient", target: azure(ir.AzureIdentity{TenantID: testClientID}), wantErr: "client_id is required"},
		{name: "AzureClient", target: azure(ir.AzureIdentity{TenantID: testClientID, ClientID: "etl"}), wantErr: "client_id"},
		{name: "AzurePlainHTTP", target: azure(ir.AzureIdentity{
			TenantID: testClientID, ClientID: testClientID, AuthorityHost: "http://login.example",
		}), wantErr: "authority_host must be an absolute https URL"},
		{name: "AzureTenantDots", target: azure(ir.AzureIdentity{TenantID: "..", ClientID: testClientID}), wantErr: "tenant_id"},

		{name: "VaultAllSettings", target: vault(ir.VaultIdentity{
			Address: "https://127.0.0.1:8200", Role: "etl", Mount: "teams/jwt.v2", Namespace: "admin/data", CACert: "/etc/ssl/vault.pem",
		})},
		{name: "VaultNoAddress", target: vault(ir.VaultIdentity{Role: "etl"}), wantErr: "address is required"},
		{name: "VaultNoRole", target: vault(ir.VaultIdentity{Address: "https://vault.example"}), wantErr: "role is required"},
		{name: "VaultMount", target: vault(ir.VaultIdentity{Address: "https://vault.example", Role: "etl", Mount: "/jwt/"}), wantErr: "mount"},
		{name: "VaultMountDots", target: vault(ir.VaultIdentity{Address: "https://vault.example", Role: "etl", Mount: "../../sys"}), wantErr: "mount"},
		// A login sends the token and gets a Vault token back.
		{name: "VaultPlainHTTP", target: vault(ir.VaultIdentity{Address: "http://127.0.0.1:8200", Role: "etl"}), wantErr: "address must be an absolute https URL"},
		{name: "VaultQuery", target: vault(ir.VaultIdentity{Address: "https://vault.example?x=1", Role: "etl"}), wantErr: "address"},
		{name: "VaultNoAudience", target: ir.IdentityTarget{
			Provider: ir.IdentityProviderVault, Vault: &ir.VaultIdentity{Address: "https://vault.example", Role: "etl"},
		}, wantErr: "audience is required"},

		{name: "OIDCNoAudience", target: ir.IdentityTarget{Provider: ir.IdentityProviderOIDC}, wantErr: "audience is required"},

		{name: "Scope", target: ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "api", Scope: "step"}, wantErr: `scope "step" must be dag, namespace, or server`},
		{name: "UnknownProvider", target: ir.IdentityTarget{Provider: "github"}, wantErr: `unknown identity provider "github"`},
		{name: "NoSettings", target: ir.IdentityTarget{Provider: ir.IdentityProviderAWS}, wantErr: "the settings of aws are required"},
		{name: "SettingsOfAnotherProvider", target: ir.IdentityTarget{
			Provider: ir.IdentityProviderOIDC, Audience: "api", AWS: &ir.AWSIdentity{RoleARN: testRoleARN},
		}, wantErr: "takes no settings of aws"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.target.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	// A target is shown to everyone who can read the DAG, and so are its errors.
	t.Run("PasswordInURL", func(t *testing.T) {
		t.Parallel()
		err := vault(ir.VaultIdentity{Address: "https://admin:hunter2@vault.example", Role: "etl"}).Validate()
		require.ErrorContains(t, err, "address must not hold a user name or password")
		assert.NotContains(t, err.Error(), "hunter2")
	})
}

// An identity counts once, however many steps name it, and reaches a step from
// the DAG only where the step inherits it.
func TestIdentityUses(t *testing.T) {
	t.Parallel()
	target := func(role string) ir.Identity {
		return ir.Identity{Target: &ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: role}}}
	}
	own, shared := target("arn:aws:iam::111122223333:role/own"), target("arn:aws:iam::111122223333:role/shared")
	warehouse := ir.Identity{Connection: "warehouse"}
	dag := &ir.DAG{
		Identities: []ir.Identity{shared},
		Secrets: []secretref.Ref{
			{Name: "OWN", Provider: "aws"},
			{Name: "NAMED", Provider: "vault", Identity: "billing"},
			{Name: "PROCESS", Provider: "aws", Identity: secretref.IdentityNone},
			{Name: "OTHER", Provider: "gcp"},
		},
		Steps: []ir.Step{
			{Name: "inherits", InheritsIdentity: true},
			{Name: "names", Identities: []ir.Identity{own, warehouse}},
			{Name: "each", Foreach: &ir.ForeachConfig{Steps: []ir.Step{{Name: "body", Identities: []ir.Identity{warehouse}}}}},
			{Name: "none"},
		},
		HandlerOn: ir.HandlerOn{Failure: &ir.Step{Name: "onFailure", Identities: []ir.Identity{target("arn:aws:iam::111122223333:role/shared")}}},
	}
	assert.Equal(t, []ir.IdentityUse{
		{Identity: shared, OfDAG: true, Steps: []string{"inherits", "onFailure"}, Secrets: []string{"OWN"}},
		{Identity: ir.Identity{Connection: "billing"}, Secrets: []string{"NAMED"}},
		{Identity: own, Steps: []string{"names"}},
		{Identity: warehouse, Steps: []string{"names", "body"}},
	}, dag.IdentityUses())
	assert.Empty(t, (&ir.DAG{Steps: []ir.Step{{Name: "none"}}}).IdentityUses())
}
