// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// connectionIssues returns the issues of body that depend on the
// connections of the DAG's workspace.
func connectionIssues(body api.ValidateDAGSpec200JSONResponse) []api.ValidationIssue {
	var issues []api.ValidationIssue
	for _, issue := range body.Issues {
		if issue.Source == api.ValidationIssueSourceConnection {
			issues = append(issues, issue)
		}
	}
	return issues
}

// The editor reports a connection that the DAG's workspace lacks, one that
// fails the admission checks, and one whose provider the field cannot use.
// The warnings block neither saving nor running.
func TestEditorConnectionIssues(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = true }))
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	for _, conn := range []*connection.Connection{
		{
			Name: "api", Provider: connection.ProviderOAuth2, App: "app", Grant: connection.GrantClientCredentials,
			Scopes: []string{"read"}, BoundHosts: []string{"api.example.com"},
		},
		{
			Name: "tracker", Provider: connection.ProviderMCP, App: "app", Grant: connection.GrantAuthorizationCode,
			Resource: "https://mcp.example.com/mcp",
		},
	} {
		conn.Workspace = secret.GlobalWorkspace
		_, err := store.Create(server.Context, conn)
		require.NoError(t, err)
	}

	for _, tt := range []struct {
		name      string
		spec      string
		fieldPath string
		message   string
	}{
		{
			name:      "Missing",
			spec:      "steps:\n  - name: fetch\n    action: http.request\n    with:\n      connection: absent\n      method: GET\n      url: https://api.example.com/items\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "fetch": connection "absent" is not in the connections of DAGs without a workspace label; a run fails before its first step`,
		},
		{
			name:      "Admission",
			spec:      "steps:\n  - name: fetch\n    action: http.request\n    with:\n      connection: api\n      method: GET\n      url: https://other.example.com/items\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "fetch": connection "api": http.request URL host other.example.com is not one of its bound hosts (api.example.com)`,
		},
		{
			// Steps that share a connection are checked one by one.
			name:      "AdmissionNamesItsStep",
			spec:      "steps:\n  - name: list\n    action: http.request\n    with:\n      connection: api\n      method: GET\n      url: https://api.example.com/items\n  - name: fetch\n    action: http.request\n    with:\n      connection: api\n      method: GET\n      url: https://other.example.com/items\n",
			fieldPath: "steps[1].with.connection",
			message:   `step "fetch": connection "api": http.request URL host other.example.com is not one of its bound hosts (api.example.com)`,
		},
		{
			name:      "ProviderInHTTPRequest",
			spec:      "steps:\n  - name: fetch\n    action: http.request\n    with:\n      connection: tracker\n      method: GET\n      url: https://mcp.example.com/items\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "fetch": connection "tracker" is an mcp connection, whose token is only for its MCP server; use an oauth2 connection`,
		},
		{
			name:      "ProviderInMailAccount",
			spec:      "mail_accounts:\n  ops@example.com:\n    imap: {host: mcp.example.com}\n    connection: tracker\nsteps:\n  - run: echo ok\n",
			fieldPath: `mail_accounts["ops@example.com"].connection`,
			message:   `mail account "ops@example.com": connection "tracker" is an mcp connection, whose token is only for its MCP server; use an oauth2 connection`,
		},
		{
			name:      "ProviderInSMTP",
			spec:      "smtp:\n  host: mcp.example.com\n  username: ops@example.com\n  connection: tracker\nsteps:\n  - run: echo ok\n",
			fieldPath: "smtp.connection",
			message:   `smtp: connection "tracker" is an mcp connection, whose token is only for its MCP server; use an oauth2 connection`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := validateIssues(t, server, tt.spec)
			require.True(t, body.Valid)
			issues := connectionIssues(body)
			require.Len(t, issues, 1)
			issue := issues[0]
			assert.Equal(t, api.ValidationIssueSeverityWarning, issue.Severity)
			assert.Equal(t, tt.message, issue.Message)
			assert.Contains(t, body.Warnings, issue.Message)
			require.NotNil(t, issue.FieldPath)
			assert.Equal(t, tt.fieldPath, *issue.FieldPath)
		})
	}
}

// With connections on, the editor warns on each mail oauth block, in a
// mail account and in smtp, pointing to connection: and the import. The
// blocks stay valid, and with connections off nothing is said.
func TestEditorOAuthBlockIssues(t *testing.T) {
	t.Parallel()
	const spec = `mail_accounts:
  Support@Example.com:
    provider: microsoft
    oauth: {provider: microsoft_refresh, client_id: client, refresh_token: token}
  team@example.com:
    password: app-password
    imap: {host: imap.example.com}
smtp:
  username: ops@example.com
  oauth: {provider: microsoft, tenant_id: tenant, client_id: client, client_secret: secret}
steps:
  - run: echo ok
`
	on := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = true }))
	body := validateIssues(t, on, spec)
	require.True(t, body.Valid)
	issues := connectionIssues(body)
	require.Len(t, issues, 2)
	for i, want := range []struct{ label, fieldPath string }{
		{`mail account "Support@Example.com"`, `mail_accounts["Support@Example.com"].oauth`},
		{"smtp", "smtp.oauth"},
	} {
		assert.Equal(t, api.ValidationIssueSeverityWarning, issues[i].Severity)
		assert.True(t, strings.HasPrefix(issues[i].Message, want.label+": the oauth block is deprecated"), issues[i].Message)
		assert.Contains(t, issues[i].Message, "connection:")
		assert.Contains(t, issues[i].Message, "dagu connection import")
		require.NotNil(t, issues[i].FieldPath)
		assert.Equal(t, want.fieldPath, *issues[i].FieldPath)
	}

	off := test.SetupServer(t)
	body = validateIssues(t, off, spec)
	require.True(t, body.Valid)
	assert.Empty(t, connectionIssues(body))
}
