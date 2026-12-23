// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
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
	server := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled, c.WorkloadIdentityEnabled = true, true }))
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
		{
			Name: "vendor-api", Provider: connection.ProviderOIDC, Grant: connection.GrantWorkloadIdentity,
			Identity: &ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"},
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
			name:      "IdentityInMailAccount",
			spec:      "mail_accounts:\n  ops@example.com:\n    imap: {host: imap.example.com}\n    connection: vendor-api\nsteps:\n  - run: echo ok\n",
			fieldPath: `mail_accounts["ops@example.com"].connection`,
			message:   `mail account "ops@example.com": connection "vendor-api": an identity connection serves only identity`,
		},
		{
			name:      "MissingInIdentity",
			spec:      "identity: absent\nsteps:\n  - run: echo ok\n",
			fieldPath: "identity",
			message:   `identity: connection "absent" is not in the connections of DAGs without a workspace label; a run fails before its first step`,
		},
		{
			name:      "MissingInStepIdentities",
			spec:      "steps:\n  - name: load\n    identity: [vendor-api, absent]\n    run: echo ok\n",
			fieldPath: "steps[0].identity[1]",
			message:   `step "load": connection "absent" is not in the connections of DAGs without a workspace label; a run fails before its first step`,
		},
		{
			name:      "ProviderInStepIdentity",
			spec:      "steps:\n  - name: load\n    identity: api\n    run: echo ok\n",
			fieldPath: "steps[0].identity",
			message:   `step "load": connection "api": identity takes only an identity connection, not one of the provider oauth2`,
		},
		{
			name:      "MissingInSecretIdentity",
			spec:      "secrets:\n  - name: TOKEN\n    provider: aws\n    key: etl/token\n    options: {identity: absent}\nsteps:\n  - run: echo ok\n",
			fieldPath: "secrets[0].options.identity",
			message:   `secret "TOKEN": connection "absent" is not in the connections of DAGs without a workspace label; a run fails before its first step`,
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
	off := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = false }))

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

// With ai.require_connections, the editor warns on each model step that
// admission refuses with connection_required, and on no other step (Spec 093
// "Policy").
func TestEditorRequireConnections(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.AI.RequireConnections = true }))
	body := validateIssues(t, server, "steps:\n  - run: echo ok\n  - id: review\n    action: harness.run\n    with: {provider: claude, prompt: Review.}\n")
	require.True(t, body.Valid, body.Errors)
	issues := connectionIssues(body)
	require.Len(t, issues, 1)
	assert.Equal(t, api.ValidationIssueSeverityWarning, issues[0].Severity)
	assert.Contains(t, issues[0].Message, `step "review": field 'with.connection': connection_required`)
}

// dagu_change refuses the steps on which the editor warns, as dagu validate
// does.
func TestMCPChangeRequireConnections(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(c *config.Config) { c.AI.RequireConnections = true }))
	output, failed := callMCP(t, connectMCP(t, server, ""), "dagu_change", map[string]any{
		"mode": "apply", "name": "review",
		"spec": "steps:\n  - id: review\n    action: harness.run\n    with: {provider: claude, prompt: Review.}\n",
	})
	require.False(t, failed, output)
	assert.Equal(t, false, output["valid"])
	assert.Equal(t, false, output["applied"])
	errs, _ := output["errors"].([]any)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `step "review": field 'with.connection': connection_required`)
	assert.NoFileExists(t, filepath.Join(server.Config.Paths.DAGsDir, "review.yaml"))
}

// The editor checks the model connections of a chat.completion step as a run
// does: a model connection that serves a protocol of chat.completion passes,
// one that serves none fails with protocol_mismatch, and a connection of
// another provider fails. Each warning points at the key that names the
// connection, in the step or in the DAG-level llm block it inherits.
// modelConnectionServer returns a server with connections on and, in the
// global workspace, the model connections anthropic-main, which serves
// anthropic-messages, and openai-responses, which serves openai-responses,
// and the oauth2 connection api. opts set up the server further.
func modelConnectionServer(t *testing.T, opts ...test.HelperOption) test.Server {
	t.Helper()
	server := test.SetupServer(t, append([]test.HelperOption{
		test.WithConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = true }),
	}, opts...)...)
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	modelConnection := func(name, preset string, protocol connection.Protocol, origin string) *connection.Connection {
		return &connection.Connection{
			Name: name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
			Model: &connection.ModelSettings{Preset: preset, Protocols: map[connection.Protocol]connection.ModelProtocol{
				protocol: {Origin: origin, Auth: connection.AuthBearer},
			}},
		}
	}
	for _, conn := range []*connection.Connection{
		modelConnection("anthropic-main", "anthropic", connection.ProtocolAnthropicMessages, "https://api.anthropic.com"),
		modelConnection("openai-responses", "openai", connection.ProtocolOpenAIResponses, "https://api.openai.com"),
		{
			Name: "api", Provider: connection.ProviderOAuth2, App: "app", Grant: connection.GrantClientCredentials,
			Scopes: []string{"read"}, BoundHosts: []string{"api.example.com"},
		},
	} {
		conn.Workspace = secret.GlobalWorkspace
		_, err := store.Create(server.Context, conn)
		require.NoError(t, err)
	}
	return server
}

func TestEditorChatConnectionIssues(t *testing.T) {
	t.Parallel()
	server := modelConnectionServer(t)

	const chatStep = "steps:\n  - name: summarize\n    action: chat.completion\n    with:\n      prompt: Hi.\n"
	for _, tt := range []struct {
		name      string
		spec      string
		fieldPath string
		message   string
	}{
		{name: "ModelConnection", spec: chatStep + "      connection: anthropic-main\n      model: claude-sonnet-4-6\n"},
		{
			name:      "ProtocolMismatch",
			spec:      chatStep + "      connection: openai-responses\n      model: gpt-5\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "summarize": chat.completion cannot use connection "openai-responses": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`,
		},
		{
			name:      "NotModelConnection",
			spec:      chatStep + "      model:\n        - {provider: openai, name: gpt-4o}\n        - {connection: api, name: gpt-4o}\n",
			fieldPath: "steps[0].with.model[1].connection",
			message:   `step "summarize": connection "api": a model step needs a model connection, not a oauth2 connection (chat.completion)`,
		},
		{
			// The step names the DAG's connection itself, so the warning
			// points at the step.
			name:      "StepNamesDAGConnection",
			spec:      "llm: {connection: openai-responses, model: gpt-5}\n" + chatStep + "      connection: openai-responses\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "summarize": chat.completion cannot use connection "openai-responses": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`,
		},
		{
			// The step sets only its model and takes the DAG's connection.
			name:      "StepModelDAGConnection",
			spec:      "llm: {connection: openai-responses, model: gpt-5}\n" + chatStep + "      model: gpt-5-mini\n",
			fieldPath: "llm.connection",
			message:   `step "summarize": chat.completion cannot use connection "openai-responses": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`,
		},
		{
			name:      "DAGDefault",
			spec:      "llm: {connection: openai-responses, model: gpt-5}\n" + chatStep,
			fieldPath: "llm.connection",
			message:   `step "summarize": chat.completion cannot use connection "openai-responses": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := validateIssues(t, server, tt.spec)
			require.True(t, body.Valid, body.Errors)
			issues := connectionIssues(body)
			if tt.message == "" {
				assert.Empty(t, issues)
				return
			}
			require.Len(t, issues, 1)
			assert.Equal(t, tt.message, issues[0].Message)
			require.NotNil(t, issues[0].FieldPath)
			assert.Equal(t, tt.fieldPath, *issues[0].FieldPath)
		})
	}
}

// The editor checks the connection of each harness.run attempt with the
// attempt's CLI as the consumer, and points each warning at the key that
// names the connection: the attempt's own, or that of the DAG-level llm or
// harness block it inherits.
func TestEditorHarnessConnectionIssues(t *testing.T) {
	t.Parallel()
	server := modelConnectionServer(t)

	const harnessStep = "steps:\n  - name: review\n    action: harness.run\n"
	const codexMismatch = `step "review": codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`
	const claudeMismatch = `step "review": claude cannot use connection "openai-responses": it serves openai-responses, and claude needs anthropic-messages`
	for _, tt := range []struct {
		name      string
		spec      string
		fieldPath string
		message   string
	}{
		{name: "ModelConnection", spec: harnessStep + "    with: {provider: claude, connection: anthropic-main, model: sonnet, prompt: Review.}\n"},
		// An attempt that names no connection takes llm.connection only
		// under ai.require_connections, so without it nothing is checked.
		{name: "InheritedWithoutPolicy", spec: "llm: {connection: absent, model: gpt-5}\n" + harnessStep + "    with: {provider: codex, prompt: Review.}\n"},
		{
			name:      "ProtocolMismatch",
			spec:      harnessStep + "    with: {provider: codex, connection: anthropic-main, model: gpt-5, prompt: Review.}\n",
			fieldPath: "steps[0].with.connection",
			message:   codexMismatch,
		},
		{
			name:      "Fallback",
			spec:      harnessStep + "    with:\n      provider: copilot\n      prompt: Review.\n      fallback: [{provider: codex, connection: anthropic-main, model: gpt-5}]\n",
			fieldPath: "steps[0].with.fallback[0].connection",
			message:   codexMismatch,
		},
		{
			name:      "LegacyConfig",
			spec:      "steps:\n  - name: review\n    type: harness\n    command: Review.\n    config: {provider: codex, connection: anthropic-main, model: gpt-5}\n",
			fieldPath: "steps[0].config.connection",
			message:   codexMismatch,
		},
		{
			name:      "NotModelConnection",
			spec:      harnessStep + "    with: {provider: claude, connection: api, model: sonnet, prompt: Review.}\n",
			fieldPath: "steps[0].with.connection",
			message:   `step "review": connection "api": a model step needs a model connection, not a oauth2 connection (claude)`,
		},
		{
			name:      "HarnessDefaults",
			spec:      "harness: {provider: claude, connection: openai-responses, model: gpt-5}\n" + harnessStep + "    with: {prompt: Review.}\n",
			fieldPath: "harness.connection",
			message:   claudeMismatch,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := validateIssues(t, server, tt.spec)
			require.True(t, body.Valid, body.Errors)
			issues := connectionIssues(body)
			if tt.message == "" {
				assert.Empty(t, issues)
				return
			}
			require.Len(t, issues, 1)
			assert.Equal(t, tt.message, issues[0].Message)
			require.NotNil(t, issues[0].FieldPath)
			assert.Equal(t, tt.fieldPath, *issues[0].FieldPath)
		})
	}
}

// addGeminiConnection adds to server, in the global workspace, the model
// connection gemini-main, which serves gemini-generate-content.
func addGeminiConnection(t *testing.T, server test.Server) {
	t.Helper()
	store, err := persisfile.NewServerStores(server.Config).ConnectionStore()
	require.NoError(t, err)
	_, err = store.Create(server.Context, &connection.Connection{
		Workspace: secret.GlobalWorkspace, Name: "gemini-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "google-gemini", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolGeminiGenerateContent: {Origin: "https://generativelanguage.googleapis.com", Auth: connection.AuthXGoogAPIKey},
		}},
	})
	require.NoError(t, err)
}

// The editor checks the effort level of each attempt against the protocol
// that its CLI uses on the connection, as admission does: kilo takes no
// level above high on gemini-generate-content, and every level on
// anthropic-messages (Spec 093 "CLIs").
func TestEditorProtocolEffortIssues(t *testing.T) {
	t.Parallel()
	server := modelConnectionServer(t)
	addGeminiConnection(t, server)

	const harnessStep = "steps:\n  - name: review\n    action: harness.run\n"
	for _, tt := range []struct {
		name    string
		spec    string
		message string
	}{
		{name: "OtherProtocol", spec: harnessStep + "    with: {provider: kilo, connection: anthropic-main, model: sonnet, effort: xhigh, prompt: Review.}\n"},
		{
			name:    "Gemini",
			spec:    harnessStep + "    with: {provider: kilo, connection: gemini-main, model: gemini-3-pro, effort: xhigh, prompt: Review.}\n",
			message: `step "review": field 'with.effort': effort_unsupported: the provider "kilo" accepts the effort levels low, medium, high on gemini-generate-content`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := validateIssues(t, server, tt.spec)
			require.True(t, body.Valid, body.Errors)
			issues := connectionIssues(body)
			if tt.message == "" {
				assert.Empty(t, issues)
				return
			}
			require.Len(t, issues, 1)
			assert.Equal(t, api.ValidationIssueSeverityWarning, issues[0].Severity)
			assert.Equal(t, tt.message, issues[0].Message)
		})
	}
}
