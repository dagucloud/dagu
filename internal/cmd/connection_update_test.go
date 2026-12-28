// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v3/api/v1"
)

// updateIdentityWith runs update on the connection name with args as its flags.
func updateIdentityWith(t *testing.T, c *connectionCLI, name string, args ...string) error {
	t.Helper()
	cmd := &cobra.Command{Use: "update"}
	initFlags(cmd, identityUpdateFlags()...)
	require.NoError(t, cmd.ParseFlags(args))
	given, err := givenIdentitySettings(&Context{Context: t.Context(), Command: cmd})
	require.NoError(t, err)
	return c.updateIdentity(t.Context(), name, given)
}

// The API replaces all settings, so the request holds those without a flag too.
// The setup is named only when it, or the tokens, are other ones than before.
func TestConnectionUpdateIdentity(t *testing.T) {
	t.Parallel()
	const (
		otherRole = "arn:aws:iam::111122223333:role/dagu-etl"
		pool      = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
		account   = "loader@example-plant.iam.gserviceaccount.com"
		vaultURL  = "https://vault.example:8200"
		tenant    = "contoso.example"
		clientID  = "11111111-2222-3333-4444-555555555555"

		noSetup  = ""
		perDAG   = "'dagu identity setup <dag> --identity target --namespace ops' for each DAG that uses it"
		oneSetup = "'dagu identity setup --identity target --namespace ops'"
	)
	namespaceScope := new(api.ConnectionIdentityScopeNamespace)
	for name, tt := range map[string]struct {
		provider     api.ConnectionProviderName
		before, want api.ConnectionIdentity
		args         []string
		setup        string
	}{
		"RoleKeepsTheRest": {
			provider: api.ConnectionProviderNameAws,
			before:   api.ConnectionIdentity{RoleArn: new(testRoleARN), Region: new("us-east-1"), Scope: namespaceScope},
			args:     []string{"--role-arn", otherRole},
			want:     api.ConnectionIdentity{RoleArn: new(otherRole), Region: new("us-east-1"), Scope: namespaceScope},
			setup:    oneSetup,
		},
		"EmptyClears": {
			provider: api.ConnectionProviderNameAws,
			before:   api.ConnectionIdentity{RoleArn: new(testRoleARN), Region: new("us-east-1")},
			args:     []string{"--region", ""},
			want:     api.ConnectionIdentity{RoleArn: new(testRoleARN)},
			setup:    noSetup,
		},
		"Scope": {
			provider: api.ConnectionProviderNameAws,
			before:   api.ConnectionIdentity{RoleArn: new(testRoleARN), Scope: namespaceScope},
			args:     []string{"--scope", "dag"},
			want:     api.ConnectionIdentity{RoleArn: new(testRoleARN), Scope: new(api.ConnectionIdentityScopeDag)},
			setup:    perDAG,
		},
		"DefaultWrittenOut": {
			provider: api.ConnectionProviderNameVault,
			before:   api.ConnectionIdentity{Address: new(vaultURL), Role: new("etl"), Audience: new("vault")},
			args:     []string{"--mount", "jwt", "--ca-cert", "/etc/ssl/vault.pem", "--scope", "dag"},
			want: api.ConnectionIdentity{
				Address: new(vaultURL), Role: new("etl"), Audience: new("vault"),
				Mount: new("jwt"), CaCert: new("/etc/ssl/vault.pem"), Scope: new(api.ConnectionIdentityScopeDag),
			},
			setup: noSetup,
		},
		"AuthorityHost": {
			provider: api.ConnectionProviderNameAzure,
			before:   api.ConnectionIdentity{TenantId: new(tenant), ClientId: new(clientID)},
			args:     []string{"--authority-host", "https://login.microsoftonline.us"},
			want:     api.ConnectionIdentity{TenantId: new(tenant), ClientId: new(clientID), AuthorityHost: new("https://login.microsoftonline.us")},
			setup:    noSetup,
		},
		"ProjectBesideAccount": {
			provider: api.ConnectionProviderNameGcp,
			before:   api.ConnectionIdentity{PoolProvider: new(pool), ServiceAccount: new(account)},
			args:     []string{"--gcp-project", "example-plant"},
			want:     api.ConnectionIdentity{PoolProvider: new(pool), ServiceAccount: new(account), Project: new("example-plant")},
			setup:    noSetup,
		},
		// The setup grants the role on this project.
		"ProjectAlone": {
			provider: api.ConnectionProviderNameGcp,
			before:   api.ConnectionIdentity{PoolProvider: new(pool)},
			args:     []string{"--gcp-project", "example-plant"},
			want:     api.ConnectionIdentity{PoolProvider: new(pool), Project: new("example-plant")},
			setup:    perDAG,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn := testIdentityConnection()
			conn.Name, conn.Provider, conn.Identity = "target", tt.provider, &tt.before
			updated := conn
			updated.Identity = &tt.want
			fake, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/target": conn, "PATCH /connections/target": updated})
			c, out := testConnectionCLI(client, strings.NewReader(""), nil)

			require.NoError(t, updateIdentityWith(t, c, "target", tt.args...))
			var body api.UpdateConnectionRequest
			fake.body(t, "PATCH /connections/target", &body)
			assert.Equal(t, api.UpdateConnectionRequest{Identity: &tt.want}, body)
			assert.Contains(t, out.String(), "Changed identity connection target.")
			if tt.setup == noSetup {
				assert.NotContains(t, out.String(), "dagu identity setup")
			} else {
				assert.Contains(t, out.String(), "The provider must trust the new settings. Run "+tt.setup)
			}
		})
	}
}

// Nothing is sent for a flag of another provider, a setting that is not valid,
// or a connection that is no identity.
func TestConnectionUpdateRefusals(t *testing.T) {
	t.Parallel()
	mail := testConnection(api.ConnectionStatusConnected, "ops@example.com")
	oauth2 := mail
	oauth2.Provider = api.ConnectionProviderNameOauth2
	static := mail
	static.Provider, static.Grant = api.ConnectionProviderNameMcp, api.ConnectionGrantStatic
	for name, tt := range map[string]struct {
		conn    api.Connection
		args    []string
		wantErr string
	}{
		"OtherProvider": {
			conn: testIdentityConnection(), args: []string{"--region", "us-east-1", "--vault-namespace", "admin", "--address", "https://vault.example"},
			wantErr: "connection aws-prod is a connection to aws, which does not take --address, --vault-namespace",
		},
		"RequiredCleared": {conn: testIdentityConnection(), args: []string{"--role-arn", ""}, wantErr: "--role-arn is required"},
		"NotValid":        {conn: testIdentityConnection(), args: []string{"--scope", "team"}, wantErr: "--scope "},
		"Google": {
			conn: mail, args: []string{"--region", "us-east-1"},
			wantErr: "connection work is a google connection, and only an identity connection has settings to update",
		},
		"Model": {
			conn: testModelConnection(), args: []string{"--region", "us-east-1"},
			wantErr: "; replace its key with 'dagu connection rotate anthropic-main --namespace ops'",
		},
		"OAuth2":    {conn: oauth2, args: []string{"--scope", "dag"}, wantErr: "; change its scopes and hosts on its page in the web UI"},
		"StaticMCP": {conn: static, args: []string{"--scope", "dag"}, wantErr: "; replace its credentials on its page in the web UI"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/" + tt.conn.Name: tt.conn})
			c, _ := testConnectionCLI(client, strings.NewReader(""), nil)
			require.ErrorContains(t, updateIdentityWith(t, c, tt.conn.Name, tt.args...), tt.wantErr)
			assert.Equal(t, []string{"GET /connections/" + tt.conn.Name + "?namespace=ops&project=ops"}, fake.sent())
		})
	}
}
