// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec020_mcp_server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

const (
	// sessionRevision is an MCP protocol revision whose clients initialize a
	// session.
	sessionRevision = "2025-11-25"
	// sessionlessRevision is the first MCP protocol revision served without
	// a session.
	sessionlessRevision = "2026-07-28"
)

func TestStreamableHTTPExposesExpectedTools(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")
	ctx := mcptest.Context(t)

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)

	names := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)

	require.Equal(t, []string{"dagu_change", "dagu_execute", "dagu_read", "dagu_sync", "dagu_watch"}, names)
}

func TestStreamableHTTPReadsReferenceResource(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")
	ctx := mcptest.Context(t)

	resources, err := session.ListResources(ctx, nil)
	require.NoError(t, err)

	var found bool
	for _, resource := range resources.Resources {
		if resource.URI == "dagu://reference/tools" {
			found = true
			require.Equal(t, "text/markdown", resource.MIMEType)
		}
	}
	require.True(t, found)

	read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "dagu://reference/tools"})
	require.NoError(t, err)
	require.Len(t, read.Contents, 1)

	content := read.Contents[0]
	require.Equal(t, "dagu://reference/tools", content.URI)
	require.Equal(t, "text/markdown", content.MIMEType)
	require.Contains(t, content.Text, "# Dagu MCP tools")
	require.Contains(t, content.Text, "dagu_read")
	require.Contains(t, content.Text, "dagu_change")
	require.Contains(t, content.Text, "dagu_execute")
}

func TestAPIKeySurfaceControlsMCPConnection(t *testing.T) {
	t.Parallel()
	server := mcptest.NewAuthServer(t)
	ctx := mcptest.Context(t)

	mcpKey := server.CreateAPIKey(t, "mcp-connect", api.CreateAPIKeyRequestAllowedSurfacesMcp)
	session := server.Connect(t, mcpKey)
	_, err := session.ListTools(ctx, nil)
	require.NoError(t, err)

	restKey := server.CreateAPIKey(t, "rest-connect", api.CreateAPIKeyRequestAllowedSurfacesRestApi)
	rejected, err := server.TryConnect(t, restKey)
	if rejected != nil {
		t.Cleanup(func() { _ = rejected.Close() })
	}
	require.Error(t, err)
}

// A client that speaks only 2026-07-28 stops when server/discover leaves that
// revision out, so the endpoint serves it without a session.
func TestSessionlessRevisionNeedsNoSession(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.ConnectWithProtocol(t, "", sessionlessRevision)
	ctx := mcptest.Context(t)

	require.Equal(t, sessionlessRevision, session.InitializeResult().ProtocolVersion)
	require.Empty(t, session.ID())
	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, result.Tools, 5)
}

// Proxies such as Cloudflare hold the response headers until the first body
// byte, so an idle standalone stream must still send a byte right away.
func TestStandaloneStreamStartsWithComment(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.ConnectWithProtocol(t, "", sessionRevision)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.Endpoint(), nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Mcp-Session-Id", session.ID())

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))

	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(line, ":"), "first line %q is not an SSE comment", line)
}

// A sessionless client receives resource updates on a subscriptions/listen
// stream, which must send a byte right away for the same reason.
func TestListenStreamStartsWithComment(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "subscriptions/listen",
		"params": map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{"dagu://reference/tools"}},
			"_meta": map[string]any{
				mcpsdk.MetaKeyProtocolVersion:    sessionlessRevision,
				mcpsdk.MetaKeyClientInfo:         map[string]any{"name": "dagu-conformance", "version": "v0.0.0"},
				mcpsdk.MetaKeyClientCapabilities: map[string]any{},
			},
		},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.Endpoint(), bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", sessionlessRevision)
	req.Header.Set("Mcp-Method", "subscriptions/listen")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))

	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(line, ":"), "first line %q is not an SSE comment", line)
}
