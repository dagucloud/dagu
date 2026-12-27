// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// An mcp connection is created from the MCP server's URL, with the kind
// of client --client names, which the server then registers, and asks for
// the scopes --scopes names. It signs in on that client as any connection
// does.
func TestConnectionAddMCP(t *testing.T) {
	t.Parallel()
	replies := pasteReplies()
	conn := testConnection(api.ConnectionStatusPending, "")
	conn.Provider, conn.Services, conn.Resource = api.ConnectionProviderNameMcp, []api.ConnectionService{}, new("https://mcp.example.com/mcp")
	replies["POST /connections"] = conn
	replies["GET /oauth-apps/app-1"] = testApp(api.OAuthClientTypeDesktop)
	pasted := "http://127.0.0.1:1/oauth/callback?code=" + url.QueryEscape(fakeCode) + "&state=" + fakeState
	fake, client := newFakeConnectionAPI(t, replies)
	c, out := testConnectionCLI(client, strings.NewReader(pasted+"\ny\n"), nil)

	err := c.addMCP(context.Background(), mcpAddRequest{
		name: "work", url: "https://mcp.example.com/mcp", client: "dcr", scopes: []string{"read", "write"}, noBrowser: true,
	})

	require.NoError(t, err, out.String())
	var body api.CreateConnectionRequest
	fake.body(t, "POST /connections", &body)
	assert.Equal(t, "https://mcp.example.com/mcp", *body.Resource)
	assert.Nil(t, body.App)
	assert.Equal(t, api.CreateConnectionRequestClientDcr, *body.Client)
	assert.Equal(t, []string{"read", "write"}, *body.Scopes)
	assert.Empty(t, body.Services)
	assert.Contains(t, fake.sent(), "POST /connections/work/authorization/confirm?namespace=ops&project=ops")
}

// Without a terminal, a request without the MCP server's URL fails, naming
// the flag.
func TestConnectionAddMCPNamesMissingURL(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.addMCP(context.Background(), mcpAddRequest{name: "work"})

	require.ErrorContains(t, err, "pass a connection name and --url")
	assert.NotContains(t, fake.sent(), "POST /connections")
}
