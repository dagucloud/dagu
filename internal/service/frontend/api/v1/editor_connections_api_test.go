// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"os"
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
// It also warns on each mail oauth block, with the replacement its provider
// has. The warnings block neither saving nor running.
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
		{
			// The spec lowercases the address, but the path names the key
			// as written, so the editor finds it.
			name:      "MixedCaseAddress",
			spec:      "mail_accounts:\n  Ops@Example.com:\n    imap: {host: mcp.example.com}\n    connection: tracker\nsteps:\n  - run: echo ok\n",
			fieldPath: `mail_accounts["Ops@Example.com"].connection`,
			message:   `mail account "Ops@Example.com": connection "tracker" is an mcp connection, whose token is only for its MCP server; use an oauth2 connection`,
		},
		{
			name:      "RefreshTokenOAuthInMailAccount",
			spec:      "mail_accounts:\n  Support@Example.com:\n    provider: microsoft\n    oauth: {provider: microsoft_refresh, client_id: client, refresh_token: token}\nsteps:\n  - run: echo ok\n",
			fieldPath: `mail_accounts["Support@Example.com"].oauth`,
			message:   `mail account "Support@Example.com": the oauth block is deprecated, and keeps working; move its refresh token into a connection with 'dagu connection import', and name the connection with connection: instead`,
		},
		{
			// A google account reads mail through the Gmail API with its
			// oauth block, but over IMAP with a connection.
			name:      "GmailAPIOAuthInMailAccount",
			spec:      "mail_accounts:\n  me@gmail.com:\n    provider: google\n    oauth: {provider: google_refresh, client_id: c, client_secret: s, refresh_token: r}\nsteps:\n  - run: echo ok\n",
			fieldPath: `mail_accounts["me@gmail.com"].oauth`,
			message:   `mail account "me@gmail.com": the oauth block is deprecated, and keeps working; a connection reads this account over IMAP and SMTP, which need the https://mail.google.com/ scope: move the refresh token into a connection with 'dagu connection import' only when it was granted that scope, otherwise add a connection that asks for it, and name the connection with connection: instead`,
		},
		{
			name:      "RefreshTokenOAuthInSMTP",
			spec:      "smtp:\n  username: ops@gmail.com\n  oauth: {provider: google_refresh, client_id: client, client_secret: secret, refresh_token: token}\nsteps:\n  - run: echo ok\n",
			fieldPath: "smtp.oauth",
			message:   `smtp: the oauth block is deprecated, and keeps working; move its refresh token into a connection with 'dagu connection import', and name the connection with connection: instead, and set host: smtp.gmail.com, which the oauth block implied`,
		},
		{
			name:      "ClientCredentialsOAuthInSMTP",
			spec:      "smtp:\n  username: ops@example.com\n  oauth: {provider: microsoft, tenant_id: tenant, client_id: client, client_secret: secret}\nsteps:\n  - run: echo ok\n",
			fieldPath: "smtp.oauth",
			message:   `smtp: the oauth block is deprecated, and keeps working; name an oauth2 connection with the client_credentials grant with connection: instead, and set host: smtp.office365.com, which the oauth block implied`,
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

// No warning is given for an oauth block that no connection replaces yet,
// a google_service_account one, for one that a base config holds, which
// the editor does not show, or for any block while connections are off.
func TestEditorOAuthBlockQuiet(t *testing.T) {
	t.Parallel()
	const refreshBlock = "smtp:\n  username: ops@gmail.com\n  oauth: {provider: google_refresh, client_id: client, client_secret: secret, refresh_token: token}\n"
	enable := test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = true })
	on := test.SetupServer(t, enable)
	withBase := test.SetupServer(t, enable)
	require.NoError(t, os.WriteFile(withBase.Config.Paths.BaseConfig, []byte(refreshBlock), 0o600))
	off := test.SetupServer(t)

	for _, tt := range []struct {
		name   string
		server test.Server
		spec   string
	}{
		{name: "ServiceAccount", server: on, spec: "smtp:\n  username: ops@gmail.com\n  oauth: {provider: google_service_account, service_account_json: '{}'}\nsteps:\n  - run: echo ok\n"},
		{name: "BaseConfig", server: withBase, spec: "steps:\n  - run: echo ok\n"},
		{name: "ConnectionsOff", server: off, spec: refreshBlock + "steps:\n  - run: echo ok\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := validateIssues(t, tt.server, tt.spec)
			require.True(t, body.Valid, body.Errors)
			assert.Empty(t, connectionIssues(body))
		})
	}
}
