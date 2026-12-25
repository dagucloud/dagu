// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// list prints each connection of the namespace with its account, without
// the account's control characters, and its status, or says that the
// namespace has none.
func TestConnectionList(t *testing.T) {
	t.Parallel()
	pending := testConnection(api.ConnectionStatusPending, "")
	pending.Name = "team"
	pending.Services = append(pending.Services, api.ConnectionService{Name: "calendar", Access: api.ConnectionAccessWrite})
	odd := testConnection(api.ConnectionStatusConnected, "\x1b[2Jodd@example.com")
	odd.Name = "odd"
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections": api.ConnectionListResponse{Connections: []api.Connection{
			testConnection(api.ConnectionStatusConnected, "ops@example.com"), pending, odd,
		}},
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.list(context.Background()))

	assert.Contains(t, fake.sent(), "GET /connections?namespace=ops&project=ops")
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 4)
	assert.Equal(t, []string{"NAME", "PROVIDER", "ACCOUNT", "STATUS", "SERVICES"}, strings.Fields(lines[0]))
	assert.Equal(t, []string{"work", "google", "ops@example.com", "connected", "gmail"}, strings.Fields(lines[1]))
	assert.Equal(t, []string{"team", "google", "-", "pending", "gmail,calendar:write"}, strings.Fields(lines[2]))
	assert.Equal(t, []string{"odd", "google", "[2Jodd@example.com", "connected", "gmail"}, strings.Fields(lines[3]))

	fake.set("GET /connections", api.ConnectionListResponse{Connections: []api.Connection{}})
	c, out = testConnectionCLI(client, strings.NewReader(""), nil)
	c.remoteContext = "production"
	require.NoError(t, c.list(context.Background()))
	assert.Equal(t, "No connections in namespace ops. Add one with 'dagu connection add google --namespace ops --context production'.\n", out.String())
}

// show prints the connection with its app's name when the caller may read
// the app, its ID when the API refuses the app, and the error beside the
// ID otherwise. It says how to grant a missing scope, and drops the
// control characters of a provider's reason.
func TestConnectionShow(t *testing.T) {
	t.Parallel()
	conn := testConnection(api.ConnectionStatusNeedsReconnect, "ops@example.com")
	conn.StatusReason = new("invalid_grant: Token has been \x1b[2Jexpired or revoked.")
	conn.Services[0].MissingScopes = []string{"https://www.googleapis.com/auth/gmail.readonly"}
	tests := []struct {
		name    string
		app     any
		wantApp string
	}{
		{name: "AppReadable", app: testApp(api.OAuthClientTypeDesktop), wantApp: `App:\s+google-agent \(app-1\)\n`},
		{name: "AppHidden", app: http.StatusForbidden, wantApp: `App:\s+app-1\n`},
		{name: "AppFailed", app: http.StatusInternalServerError, wantApp: `App:\s+app-1 \(not read: Internal Server Error\)\n`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/work": conn, "GET /oauth-apps/app-1": tt.app})
			c, out := testConnectionCLI(client, strings.NewReader(""), nil)

			require.NoError(t, c.show(context.Background(), "work"))

			printed := out.String()
			assert.Regexp(t, tt.wantApp, printed)
			assert.Contains(t, printed, "needs_reconnect: invalid_grant: Token has been [2Jexpired or revoked.")
			assert.NotContains(t, printed, "\x1b")
			assert.Contains(t, printed, "Service gmail lacks https://www.googleapis.com/auth/gmail.readonly. Run 'dagu connection reconnect work --namespace ops' to grant it.")
		})
	}
}

// show prints a model connection's preset, each protocol's origin and
// auth form, its allowed models, and when its key was set, reads no app,
// and names rotate for a rejected key.
func TestConnectionShowModel(t *testing.T) {
	t.Parallel()
	conn := testModelConnection()
	conn.Status, conn.StatusReason = api.ConnectionStatusNeedsReconnect, new("key rejected")
	conn.Protocols = &map[string]api.ModelProtocol{
		"openai-responses": {Origin: "https://api.openai.com", Auth: api.ModelAuthBearer},
		"openai-chat":      {Origin: "https://api.openai.com", Auth: api.ModelAuthBearer},
	}
	conn.Preset, conn.AllowedModels = new("openai"), &[]string{"gpt-5", "gpt-5-mini"}
	fake, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/anthropic-main": conn})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.show(context.Background(), "anthropic-main"))

	assert.Equal(t, []string{"GET /connections/anthropic-main?namespace=ops&project=ops"}, fake.sent())
	assert.Regexp(t, `Provider:\s+model\n`+
		`Status:\s+needs_reconnect: key rejected\n`+
		`Preset:\s+openai\n`+
		`Protocol openai-chat:\s+https://api.openai.com \(bearer\)\n`+
		`Protocol openai-responses:\s+https://api.openai.com \(bearer\)\n`+
		`Allowed models:\s+gpt-5, gpt-5-mini\n`+
		`Key:\s+set at `+regexp.QuoteMeta(formatConnectionTime(&testKeyUpdatedAt))+`\n`, out.String())
	assert.NotContains(t, out.String(), "App:")
	assert.Contains(t, out.String(), "The provider rejected the key. Run 'dagu connection rotate anthropic-main --namespace ops' to replace it.")
}

// list prints the model connections in a table of their own, after the
// sign-in connections, with their preset, protocol origins, allowed
// models, the first three of a longer list, and key.
func TestConnectionListModel(t *testing.T) {
	t.Parallel()
	limited := testModelConnection()
	limited.Name, limited.AllowedModels = "limited", &[]string{"m1", "m2", "m3", "m4", "m5"}
	local := testModelConnection()
	local.Name, local.Preset, local.Grant = "local", new("ollama"), api.ConnectionGrantNone
	local.Protocols = &map[string]api.ModelProtocol{
		"openai-chat":        {Origin: "http://localhost:11434", Auth: api.ModelAuthBearer},
		"anthropic-messages": {Origin: "http://localhost:11434", Auth: api.ModelAuthBearer},
	}
	_, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections": api.ConnectionListResponse{Connections: []api.Connection{
			testModelConnection(), testConnection(api.ConnectionStatusConnected, "ops@example.com"), limited, local,
		}},
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.list(context.Background()))

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 7)
	assert.Equal(t, []string{"work", "google", "ops@example.com", "connected", "gmail"}, strings.Fields(lines[1]))
	assert.Empty(t, lines[2])
	assert.Equal(t, []string{"NAME", "PRESET", "STATUS", "PROTOCOLS", "ALLOWED", "MODELS", "KEY"}, strings.Fields(lines[3]))
	keySet := "set at " + formatConnectionTime(&testKeyUpdatedAt)
	assert.Regexp(t, `^anthropic-main\s+anthropic\s+connected\s+anthropic-messages=https://api.anthropic.com\s+every model\s+`+keySet+`$`, lines[4])
	assert.Regexp(t, `^limited\s+.*\s+m1, m2, m3 \+2 more\s+`+keySet+`$`, lines[5])
	assert.Regexp(t, `^local\s+ollama\s+connected\s+anthropic-messages=http://localhost:11434,openai-chat=http://localhost:11434\s+every model\s+none, for a local model$`, lines[6])
}

// tools prints each service's tools as a table without control
// characters, a tab becoming a space, and fails when a service's tools
// could not be listed.
func TestConnectionTools(t *testing.T) {
	t.Parallel()
	listed := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	resp := api.ConnectionToolsResponse{Servers: []api.ConnectionToolServer{
		{Server: "gmail", ListedAt: &listed, Tools: []api.ConnectionTool{
			{Name: "search_threads", Description: new("Search threads.\nMore text."), Annotations: &map[string]any{"readOnlyHint": true}},
			{Name: "send_message", Description: new("Send\ta \x1b[31mmessage\x1b[0m.")},
		}},
		{Server: "calendar", Tools: []api.ConnectionTool{}, Error: new("the token lacks a scope")},
	}}
	_, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/work/tools": resp})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.tools(context.Background(), "work", "", false)

	require.ErrorContains(t, err, "the tools of calendar could not be listed")
	printed := out.String()
	assert.Contains(t, printed, "gmail: 2 tools, listed "+formatConnectionTime(&listed))
	assert.Contains(t, printed, "search_threads  read-only  Search threads.")
	assert.NotContains(t, printed, "More text.")
	assert.Contains(t, printed, "send_message    writes     Send a [31mmessage[0m.")
	assert.NotContains(t, printed, "\x1b")
	assert.Contains(t, printed, "calendar: the token lacks a scope")
}

// tools --json prints the server's body as it was sent, so an input
// schema keeps an integer bound that a float would round and one beyond
// a float's range, and text keeps its angle brackets. It asks only for
// the service --server names, and fails, after printing, when a
// service's tools could not be listed.
func TestConnectionToolsJSON(t *testing.T) {
	t.Parallel()
	body := `{"servers":[{"server":"gmail","tools":[{"name":"search_threads","description":"a <b> & c",` +
		`"inputSchema":{"type":"object","properties":{"limit":{"type":"integer","maximum":9223372036854775807,"minimum":-1e400}}}}]},` +
		`{"server":"calendar","tools":[],"error":"the token lacks a scope"}]}`
	fake, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/work/tools": rawReply(body)})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.tools(context.Background(), "work", "gmail", true)

	require.ErrorContains(t, err, "the tools of calendar could not be listed")
	assert.Contains(t, fake.sent(), "GET /connections/work/tools?namespace=ops&project=ops&server=gmail")
	assert.Contains(t, out.String(), `"error": "the token lacks a scope"`)
	assert.Contains(t, out.String(), `"maximum": 9223372036854775807`)
	assert.Contains(t, out.String(), `"minimum": -1e400`)
	assert.Contains(t, out.String(), `"description": "a <b> & c"`)
	assert.True(t, json.Valid([]byte(out.String())))
}

// providers prints the redirect modes with the URI to register, and each
// available provider's services and setup pages, or its model presets. A
// provider without the available flag, as an older server lists it, is
// available.
func TestConnectionProviders(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{"GET /connection-providers": api.ConnectionProviderListResponse{
		PublicUrl: new("https://dagu.example.com"),
		Redirects: []api.ConnectionRedirect{
			{Mode: api.ConnectionRedirectModeServerCallback, ClientType: api.OAuthClientTypeWeb, RedirectUri: new("https://dagu.example.com/oauth/callback")},
			{Mode: api.ConnectionRedirectModeLoopback, ClientType: api.OAuthClientTypeDesktop},
		},
		Providers: []api.ConnectionProvider{{
			Name: api.ConnectionProviderNameGoogle,
			Services: []api.ConnectionPreset{
				{Name: "gmail", McpUrl: new("https://gmailmcp.googleapis.com/mcp/v1"), Apis: []string{"gmail.googleapis.com"}},
				{Name: "chat", Preview: true, Apis: []string{"chat.googleapis.com"}},
			},
			SetupLinks: &api.ConnectionProviderSetupLinks{AdminTrust: new("https://admin.google.com/ac/owl")},
		}, {Name: api.ConnectionProviderNameOauth2, Available: new(false)}, {
			Name: api.ConnectionProviderNameModel,
			ModelPresets: &[]api.ModelPreset{
				{Name: "openai", Protocols: []api.ModelPresetProtocol{{
					Protocol: api.ModelProtocolNameOpenaiResponses, BaseUrl: new("https://api.openai.com/v1"),
					Auth: new(api.ModelAuthBearer), HasModelsUrl: true,
				}}},
				{Name: "custom", Protocols: []api.ModelPresetProtocol{{Protocol: api.ModelProtocolNameOpenaiChat}}},
			},
		}},
	}})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.providers(context.Background()))

	printed := out.String()
	assert.Contains(t, printed, "Public URL: https://dagu.example.com")
	assert.Contains(t, printed, "server_callback  web          https://dagu.example.com/oauth/callback")
	assert.Contains(t, printed, "loopback         desktop      http://127.0.0.1 on a port the CLI picks")
	assert.Contains(t, printed, "gmail    yes                     gmail.googleapis.com")
	assert.Contains(t, printed, "chat     no (developer preview)")
	assert.Contains(t, printed, "Admin trust:  https://admin.google.com/ac/owl")
	assert.NotContains(t, printed, "Provider oauth2")
	assert.Contains(t, printed, "Provider model")
	assert.Contains(t, printed, "openai  openai-responses  https://api.openai.com/v1  bearer  yes")
	// A value that a person sets prints as "-".
	var custom []string
	for line := range strings.Lines(printed) {
		if strings.HasPrefix(strings.TrimSpace(line), "custom ") {
			custom = strings.Fields(line)
		}
	}
	assert.Equal(t, []string{"custom", "openai-chat", "-", "-", "no"}, custom)
}

// providers names the public_url config key when the server has no
// public URL.
func TestConnectionProvidersNoPublicURL(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{"GET /connection-providers": api.ConnectionProviderListResponse{
		Redirects: []api.ConnectionRedirect{{Mode: api.ConnectionRedirectModeLoopback, ClientType: api.OAuthClientTypeDesktop}},
	}})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.providers(context.Background()))

	assert.Contains(t, out.String(), "Public URL: none; set public_url for the server callback")
}

// apps list prints each app, apps remove names one by ID or a unique
// name, and an unknown name points at apps list on the same server.
func TestConnectionApps(t *testing.T) {
	t.Parallel()
	twin := testApp(api.OAuthClientTypeWeb)
	twin.Id, twin.Name = "app-3", "twin"
	twin2 := twin
	twin2.Id = "app-4"
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /oauth-apps":          api.OAuthAppListResponse{Apps: []api.OAuthApp{testApp(api.OAuthClientTypeDesktop), twin, twin2}},
		"DELETE /oauth-apps/app-1": nil,
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.NoError(t, c.listApps(context.Background()))
	assert.Contains(t, out.String(), "app-1  google-agent  google    desktop      true   ok      123-abc.apps.googleusercontent.com")

	require.NoError(t, c.removeApp(context.Background(), "google-agent"))
	assert.Contains(t, fake.sent(), "DELETE /oauth-apps/app-1?")
	assert.Contains(t, out.String(), "OAuth app google-agent (app-1) was removed.")

	require.ErrorContains(t, c.removeApp(context.Background(), "twin"), `2 OAuth apps are named "twin"; name one by its ID`)
	c.remoteContext = "production"
	require.ErrorContains(t, c.removeApp(context.Background(), "gone"), "'dagu connection apps list --context production' lists them")
}
