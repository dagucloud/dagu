// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const testRoleARN = "arn:aws:iam::111122223333:role/dagu-backup"

// identityTargets holds a target of each identity provider.
func identityTargets() map[connection.Provider]*ir.IdentityTarget {
	return map[connection.Provider]*ir.IdentityTarget{
		connection.ProviderAWS: {Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: testRoleARN}},
		connection.ProviderGCP: {Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{
			PoolProvider: "projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka",
		}},
		connection.ProviderAzure: {Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{
			TenantID: "contoso.example", ClientID: "11111111-2222-3333-4444-555555555555",
		}},
		connection.ProviderVault: {
			Provider: ir.IdentityProviderVault, Vault: &ir.VaultIdentity{Address: "https://vault.example:8200", Role: "etl"}, Audience: "vault",
		},
		connection.ProviderOIDC: {Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"},
	}
}

// identityConnection returns a valid identity connection of provider.
func identityConnection(provider connection.Provider) *connection.Connection {
	return &connection.Connection{
		Workspace: "ops", Name: "backup-s3", Provider: provider, Grant: connection.GrantWorkloadIdentity,
		Identity: identityTargets()[provider], Holder: connection.HolderLocal,
	}
}

func TestIdentityConnectionValidate(t *testing.T) {
	t.Parallel()
	for provider := range identityTargets() {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, identityConnection(provider).Validate())

			incomplete := identityConnection(provider)
			incomplete.Identity = &ir.IdentityTarget{Provider: ir.IdentityProvider(provider)}
			assert.ErrorIs(t, incomplete.Validate(), connection.ErrInvalid)
		})
	}

	tests := []struct {
		name    string
		modify  func(*connection.Connection)
		wantErr string
	}{
		{name: "NoTarget", modify: func(c *connection.Connection) { c.Identity = nil }, wantErr: "needs the settings of its target"},
		{
			name:    "TargetOfAnotherProvider",
			modify:  func(c *connection.Connection) { c.Identity = identityTargets()[connection.ProviderOIDC] },
			wantErr: "the provider aws takes no identity settings of oidc",
		},
		{name: "Setting", modify: func(c *connection.Connection) { c.Identity.AWS.RoleARN = "backup" }, wantErr: "role_arn"},
		{name: "Grant", modify: func(c *connection.Connection) { c.Grant = connection.GrantAuthorizationCode }, wantErr: "uses the workload_identity grant"},
		{name: "App", modify: func(c *connection.Connection) { c.App = "app-1" }, wantErr: "has no app"},
		{name: "Services", modify: func(c *connection.Connection) {
			c.Services = []connection.Service{{Name: "s3", Access: connection.AccessRead}}
		}, wantErr: "has no app, services"},
		{name: "Scopes", modify: func(c *connection.Connection) { c.Scopes = []string{"openid"} }, wantErr: "has no app, services, scopes"},
		{name: "BoundHosts", modify: func(c *connection.Connection) { c.BoundHosts = []string{"api.example"} }, wantErr: "bound hosts"},
		{name: "Resource", modify: func(c *connection.Connection) { c.Resource = "https://mcp.example" }, wantErr: "resource"},
		{name: "TokenExport", modify: func(c *connection.Connection) { c.AllowTokenExport = true }, wantErr: "no token to export"},
		{name: "CloudHolder", modify: func(c *connection.Connection) { c.CloudAccount = "42" }, wantErr: "cloud account"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn := identityConnection(connection.ProviderAWS)
			tt.modify(conn)
			err := conn.Validate()
			require.ErrorIs(t, err, connection.ErrInvalid)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// Only an identity connection has identity settings and their grant, and an
// identity provider takes no app.
func TestIdentityFieldsOfOthers(t *testing.T) {
	t.Parallel()
	google := func() *connection.Connection {
		return &connection.Connection{
			Workspace: "ops", Name: "mail", Provider: connection.ProviderGoogle, App: "app-1",
			Grant: connection.GrantAuthorizationCode, Holder: connection.HolderLocal,
		}
	}
	require.NoError(t, google().Validate())

	conn := google()
	conn.Identity = identityTargets()[connection.ProviderAWS]
	assert.ErrorContains(t, conn.Validate(), "identity settings are set only for an identity connection")
	conn = google()
	conn.Grant = connection.GrantWorkloadIdentity
	assert.ErrorContains(t, conn.Validate(), "the workload_identity grant is only for an identity connection")

	app := &connection.App{
		Name: "AWS", Provider: connection.ProviderAWS, Kind: connection.AppKindBYO, ClientID: "client",
		ClientType: connection.ClientTypeWeb, Status: connection.AppStatusOK,
	}
	assert.ErrorContains(t, app.Validate(), "the provider aws takes no app")
}

// An identity connection serves only the key identity, which takes no other
// connection.
func TestAdmitIdentityConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := admissionStore(t)
	identity, err := store.Create(ctx, identityConnection(connection.ProviderAWS))
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: "https://docs.example.com",
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)

	byKey := []connection.Consumer{{Name: connection.ConsumerIdentity}}
	require.NoError(t, connection.Admit(ctx, store, "ops", identity.Name, byKey, nil, nil))
	require.NoError(t, identity.AdmitOnWorker())

	for name, consumers := range map[string][]connection.Consumer{
		"None":       nil,
		"HTTP":       {{Name: "http.request"}},
		"Secret":     {{Name: "secret"}},
		"MCPServers": {{Name: connection.ConsumerMCPServers}},
		"Model":      {claudeConsumer},
		"Mixed":      {{Name: connection.ConsumerIdentity}, {Name: "http.request"}},
	} {
		err := connection.Admit(ctx, store, "ops", identity.Name, consumers, nil, nil)
		require.ErrorIs(t, err, connection.ErrIdentityConnection, name)
		assert.EqualError(t, err, `connection "backup-s3": an identity connection serves only identity`)
	}

	for _, name := range []string{"work-google", "docs", "anthropic-main"} {
		err := connection.Admit(ctx, store, "ops", name, byKey, nil, nil)
		require.ErrorIs(t, err, connection.ErrNotIdentityConnection, name)
		assert.ErrorContains(t, err, name)
	}
}
