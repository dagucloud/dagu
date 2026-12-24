// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const testRoleARN = "arn:aws:iam::111122223333:role/dagu-backup"

func testIdentityConnection() api.Connection {
	return api.Connection{
		Name: "aws-prod", Workspace: "ops", Provider: api.ConnectionProviderNameAws, Grant: api.ConnectionGrantWorkloadIdentity,
		Status: api.ConnectionStatusConnected, Identity: &api.ConnectionIdentity{RoleArn: new(testRoleARN), Region: new("us-east-1")},
		Services: []api.ConnectionService{}, Scopes: []string{}, BoundHosts: []string{}, GrantedScopes: []string{},
	}
}

// Each provider's flags become the settings of its request, with no app, key,
// or grant.
func TestConnectionAddIdentity(t *testing.T) {
	t.Parallel()
	for provider, tt := range map[ir.IdentityProvider]struct {
		args []string
		want api.ConnectionIdentity
	}{
		ir.IdentityProviderAWS: {
			[]string{"--role-arn", testRoleARN, "--region", "us-east-1"},
			api.ConnectionIdentity{RoleArn: new(testRoleARN), Region: new("us-east-1")},
		},
		ir.IdentityProviderGCP: {
			[]string{
				"--pool-provider", "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka",
				"--service-account", "loader@example-plant.iam.gserviceaccount.com", "--gcp-project", "example-plant",
			},
			api.ConnectionIdentity{
				PoolProvider:   new("projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"),
				ServiceAccount: new("loader@example-plant.iam.gserviceaccount.com"), Project: new("example-plant"),
			},
		},
		ir.IdentityProviderAzure: {
			[]string{
				"--tenant-id", "contoso.example", "--client-id", "11111111-2222-3333-4444-555555555555",
				"--authority-host", "https://login.microsoftonline.us", "--scope", "dag",
			},
			api.ConnectionIdentity{
				TenantId: new("contoso.example"), ClientId: new("11111111-2222-3333-4444-555555555555"),
				AuthorityHost: new("https://login.microsoftonline.us"), Scope: new(api.ConnectionIdentityScopeDag),
			},
		},
		ir.IdentityProviderVault: {
			[]string{
				"--address", "https://vault.example:8200", "--role", "etl", "--mount", "teams/jwt", "--vault-namespace", "admin",
				"--ca-cert", "/etc/ssl/vault.pem", "--audience", "vault",
			},
			api.ConnectionIdentity{
				Address: new("https://vault.example:8200"), Role: new("etl"), Mount: new("teams/jwt"), VaultNamespace: new("admin"),
				CaCert: new("/etc/ssl/vault.pem"), Audience: new("vault"),
			},
		},
		ir.IdentityProviderOIDC: {[]string{"--audience", "https://api.example"}, api.ConnectionIdentity{Audience: new("https://api.example")}},
	} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			created := testIdentityConnection()
			created.Name, created.Provider, created.Identity = "target", api.ConnectionProviderName(provider), &tt.want
			fake, client := newFakeConnectionAPI(t, map[string]any{"POST /connections": created})
			c, out := testConnectionCLI(client, strings.NewReader(""), nil)

			cmd := &cobra.Command{Use: string(provider)}
			initFlags(cmd, identityTargetFlags(provider)...)
			require.NoError(t, cmd.ParseFlags(tt.args))
			target, err := identityTargetOf(&Context{Context: t.Context(), Command: cmd}, provider)
			require.NoError(t, err)
			require.NoError(t, c.addIdentity(t.Context(), "target", target))

			var body api.CreateConnectionRequest
			fake.body(t, "POST /connections", &body)
			assert.Equal(t, api.CreateConnectionRequest{
				Name: "target", Provider: new(api.CreateConnectionRequestProvider(provider)),
				Services: []api.ConnectionServiceRequest{}, Identity: &tt.want,
			}, body)
			assert.Contains(t, out.String(), "Added identity connection target.")
			assert.Contains(t, out.String(), "dagu identity setup <dag> --workspace ops")
			for i := 1; i < len(tt.args); i += 2 {
				assert.Contains(t, out.String(), tt.args[i])
			}
		})
	}
}

// A person is asked for what is missing. Without a terminal, an error names it,
// and a setting that is not valid is named by its flag before any request.
func TestConnectionAddIdentityMissing(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{"POST /connections": testIdentityConnection()})
	c, out := testConnectionCLI(client, strings.NewReader("aws-prod\n"+testRoleARN+"\n"), nil)

	err := c.addIdentity(t.Context(), "", ir.NewIdentityTarget(ir.IdentityProviderVault))
	require.ErrorContains(t, err, "pass a connection name, --address, --role, --audience,")
	plain := ir.NewIdentityTarget(ir.IdentityProviderVault)
	plain.Vault.Address, plain.Vault.Role, plain.Audience = "http://vault.example", "etl", "vault"
	require.ErrorContains(t, c.addIdentity(t.Context(), "vault", plain), "--address must be an absolute https URL")
	project := ir.NewIdentityTarget(ir.IdentityProviderGCP)
	project.GCP.PoolProvider, project.GCP.Project = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka", "Not A Project"
	require.ErrorContains(t, c.addIdentity(t.Context(), "gcp", project), "--gcp-project ")
	assert.Empty(t, fake.sent())

	c.term.interactive = true
	require.NoError(t, c.addIdentity(t.Context(), "", ir.NewIdentityTarget(ir.IdentityProviderAWS)))
	assert.Contains(t, out.String(), "Connection name: Role ARN: ")
	var body api.CreateConnectionRequest
	fake.body(t, "POST /connections", &body)
	assert.Equal(t, "aws-prod", body.Name)
	assert.Equal(t, &api.ConnectionIdentity{RoleArn: new(testRoleARN)}, body.Identity)
}

// show, list, and providers print the settings of an identity connection, and
// nothing of the app and the services that it lacks.
func TestConnectionViewIdentity(t *testing.T) {
	t.Parallel()
	conn := testIdentityConnection()
	conn.Identity.Scope = new(api.ConnectionIdentityScopeNamespace)
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/aws-prod": conn,
		"GET /connections":          api.ConnectionListResponse{Connections: []api.Connection{conn, testModelConnection(), testConnection(api.ConnectionStatusConnected, "ada@example.com")}},
		"GET /connection-providers": api.ConnectionProviderListResponse{Providers: []api.ConnectionProvider{{
			Name: api.ConnectionProviderNameAws, Services: []api.ConnectionPreset{},
			IdentityFields: &[]api.ConnectionIdentityField{{Name: "roleArn", Required: true}, {Name: "scope", Default: new("dag")}},
		}}},
	})

	c, out := testConnectionCLI(client, strings.NewReader(""), nil)
	require.NoError(t, c.show(t.Context(), "aws-prod"))
	assert.Equal(t, `Name:       aws-prod
Workspace:  ops
Provider:   aws
Status:     connected
Role ARN:   arn:aws:iam::111122223333:role/dagu-backup
Region:     us-east-1
Scope:      namespace
`, out.String())
	assert.Equal(t, []string{"GET /connections/aws-prod?workspace=ops"}, fake.sent())

	c, out = testConnectionCLI(client, strings.NewReader(""), nil)
	require.NoError(t, c.list(t.Context()))
	tables := strings.Split(out.String(), "\n\n")
	require.Len(t, tables, 3)
	assert.NotContains(t, tables[0], "aws-prod")
	assert.Regexp(t, `NAME +PROVIDER +STATUS +SETTINGS\naws-prod +aws +connected +role-arn=`+testRoleARN+`, region=us-east-1, scope=namespace\n`, tables[2])

	c, out = testConnectionCLI(client, strings.NewReader(""), nil)
	require.NoError(t, c.providers(t.Context()))
	assert.Regexp(t, `Provider aws\n +SETTING +REQUIRED +DEFAULT\n +roleArn +yes +-\n +scope +no +dag\n$`, out.String())
}

// An identity connection has no refresh token to revoke, no account to sign
// in, and no key to rotate, so no command speaks of one or looks for an app.
func TestConnectionChangeIdentity(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/aws-prod":    testIdentityConnection(),
		"DELETE /connections/aws-prod": nil,
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)
	for name, change := range map[string]func(context.Context) error{
		"Reconnect": func(ctx context.Context) error { return c.reconnect(ctx, "aws-prod", true) },
		"Rotate":    func(ctx context.Context) error { return c.rotate(ctx, "aws-prod", true) },
	} {
		err := change(t.Context())
		require.ErrorContains(t, err, "is an identity connection, which has no account and no key", name)
		require.ErrorContains(t, err, "dagu identity test <dag> --identity aws-prod --workspace ops", name)
	}
	assert.NotContains(t, strings.Join(fake.sent(), "\n"), "/oauth-apps")

	require.NoError(t, c.remove(t.Context(), "aws-prod", true))
	assert.NotContains(t, out.String(), "refresh token")
	assert.Contains(t, out.String(), "The trust at the provider stays")
	assert.Contains(t, strings.Join(fake.sent(), "\n"), "DELETE /connections/aws-prod")
}
