// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert

import (
	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// IdentityTargetToProto converts the target of a workload identity to its
// wire shape.
func IdentityTargetToProto(target ir.IdentityTarget) *coordinatorv1.IdentityTarget {
	out := &coordinatorv1.IdentityTarget{
		Provider: string(target.Provider),
		Scope:    string(target.Scope),
		Audience: target.Audience,
	}
	switch {
	case target.AWS != nil:
		out.Settings = &coordinatorv1.IdentityTarget_Aws{Aws: &coordinatorv1.AWSIdentity{
			RoleArn: target.AWS.RoleARN,
			Region:  target.AWS.Region,
		}}
	case target.GCP != nil:
		out.Settings = &coordinatorv1.IdentityTarget_Gcp{Gcp: &coordinatorv1.GCPIdentity{
			PoolProvider:   target.GCP.PoolProvider,
			ServiceAccount: target.GCP.ServiceAccount,
			Project:        target.GCP.Project,
		}}
	case target.Azure != nil:
		out.Settings = &coordinatorv1.IdentityTarget_Azure{Azure: &coordinatorv1.AzureIdentity{
			TenantId:      target.Azure.TenantID,
			ClientId:      target.Azure.ClientID,
			AuthorityHost: target.Azure.AuthorityHost,
		}}
	case target.Vault != nil:
		out.Settings = &coordinatorv1.IdentityTarget_Vault{Vault: &coordinatorv1.VaultIdentity{
			Address:   target.Vault.Address,
			Role:      target.Vault.Role,
			Mount:     target.Vault.Mount,
			Namespace: target.Vault.Namespace,
			CaCert:    target.Vault.CACert,
		}}
	}
	return out
}

// ProtoToIdentityTarget converts the wire shape of the target of a workload
// identity back. It fails when the settings are not those of the provider, as
// from a coordinator with a provider that this build does not know.
func ProtoToIdentityTarget(target *coordinatorv1.IdentityTarget) (ir.IdentityTarget, error) {
	out := ir.IdentityTarget{
		Provider: ir.IdentityProvider(target.GetProvider()),
		Scope:    ir.IdentityScope(target.GetScope()),
		Audience: target.GetAudience(),
	}
	if aws := target.GetAws(); aws != nil {
		out.AWS = &ir.AWSIdentity{RoleARN: aws.GetRoleArn(), Region: aws.GetRegion()}
	}
	if gcp := target.GetGcp(); gcp != nil {
		out.GCP = &ir.GCPIdentity{
			PoolProvider:   gcp.GetPoolProvider(),
			ServiceAccount: gcp.GetServiceAccount(),
			Project:        gcp.GetProject(),
		}
	}
	if azure := target.GetAzure(); azure != nil {
		out.Azure = &ir.AzureIdentity{
			TenantID:      azure.GetTenantId(),
			ClientID:      azure.GetClientId(),
			AuthorityHost: azure.GetAuthorityHost(),
		}
	}
	if vault := target.GetVault(); vault != nil {
		out.Vault = &ir.VaultIdentity{
			Address:   vault.GetAddress(),
			Role:      vault.GetRole(),
			Mount:     vault.GetMount(),
			Namespace: vault.GetNamespace(),
			CACert:    vault.GetCaCert(),
		}
	}
	if err := out.Validate(); err != nil {
		return ir.IdentityTarget{}, err
	}
	return out, nil
}
