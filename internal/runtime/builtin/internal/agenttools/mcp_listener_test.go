// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startTestListener serves the tools of f's session until the test ends.
func startTestListener(t *testing.T, f *mcpFixture) *MCPListener {
	t.Helper()
	listener, err := StartMCPListener(context.Background(), f.session, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// connectListener opens an MCP session with the listener's secret.
func connectListener(t *testing.T, listener *MCPListener) (context.Context, *mcpsdk.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: listener.URL(), HTTPClient: &http.Client{Transport: bearer(listener.Secret())},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return ctx, session
}

// bearer adds the header Authorization to each request.
type bearer string

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(req)
}

// The listener gives the CLI only the tools of the gateway: it lists the
// offered tools and says that the list does not change, passes a call to the
// policy of the gateway, which refuses a write tool outside unattended and a
// name that it does not offer, and refuses any request other than for tools.
func TestMCPListenerTools(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"), MCPTool{Name: "docs__delete", Tool: unattended("delete").Tool})
	listener := startTestListener(t, f)
	assert.Equal(t, []string{"docs__search", "docs__delete"}, listener.ToolNames())
	ctx, session := connectListener(t, listener)
	assert.True(t, listener.Reached())

	init := session.InitializeResult()
	require.NotNil(t, init.Capabilities.Tools)
	assert.False(t, init.Capabilities.Tools.ListChanged)
	assert.Nil(t, init.Capabilities.Resources)
	assert.Nil(t, init.Capabilities.Logging)
	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 2)
	assert.Equal(t, "docs__search", tools.Tools[0].Name)

	text := func(result *mcpsdk.CallToolResult) string {
		require.Len(t, result.Content, 1)
		return result.Content[0].(*mcpsdk.TextContent).Text
	}
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__search", Arguments: map[string]any{"q": "notes"}})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Equal(t, "answer of search", text(result))
	assert.Equal(t, []string{`search {"q":"notes"}`}, f.gateway.sent())

	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__delete"})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Contains(t, text(result), "approval_required")

	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "nothing"})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Equal(t, `Error: tool_not_offered: the MCP gateway offers no tool "nothing"`, text(result))
	assert.Len(t, f.gateway.sent(), 1, "only the offered tool in unattended is sent")
	assert.Contains(t, f.log.String(), "mcp call docs search: ok in ")
	assert.Contains(t, f.log.String(), "mcp call nothing: tool_not_offered in ")

	_, err = session.ListResources(ctx, nil)
	require.ErrorContains(t, err, `the MCP gateway serves only tools, not "resources/list"`)
	_, err = session.ListPrompts(ctx, nil)
	require.Error(t, err)
}

// The listener refuses a request with another secret, Host, or path, with an
// Origin header, or with headers over 32 KiB, and none of them reaches it.
// Once closed it answers 401 to the secret too, and no longer serves.
func TestMCPListenerRefusals(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	listener := startTestListener(t, f)
	other := startTestListener(t, newMCPFixture(t))
	assert.True(t, strings.HasPrefix(listener.URL(), "http://127.0.0.1:"), listener.URL())
	assert.Len(t, listener.Secret(), 43, "32 bytes in base64url without padding")
	assert.NotEqual(t, listener.Secret(), other.Secret())

	post := func(path string, header http.Header) int {
		req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(listener.URL(), "/mcp")+path, strings.NewReader(initializeRequest))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+listener.Secret())
		for name, values := range header {
			if name == "Host" {
				req.Host = values[0]
				continue
			}
			req.Header[name] = values
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusUnauthorized, post("/mcp", http.Header{"Authorization": {"Bearer " + other.Secret()}}))
	assert.Equal(t, http.StatusForbidden, post("/mcp", http.Header{"Host": {"evil.example:80"}}))
	assert.Equal(t, http.StatusForbidden, post("/mcp", http.Header{"Origin": {"http://127.0.0.1"}}))
	assert.Equal(t, http.StatusRequestEntityTooLarge, post("/mcp", http.Header{"X-Pad": {strings.Repeat("a", 33<<10)}}))
	assert.False(t, listener.Reached(), "a refused request does not reach the listener")
	assert.Equal(t, http.StatusNotFound, post("/other", nil))
	assert.Equal(t, http.StatusOK, post("/mcp", http.Header{"Host": {"localhost"}}))
	assert.True(t, listener.Reached())

	require.NoError(t, listener.Close())
	select {
	case <-listener.served:
	default:
		t.Fatal("the listener remains")
	}
	assert.False(t, listener.authorized("Bearer "+listener.Secret()), "the secret stops working when the listener closes")
}
