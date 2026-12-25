// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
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
	listener, err := StartMCPListener(context.Background(), f.session, 0, nil, []string{addedInput})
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
		Endpoint: listener.URL(), HTTPClient: &http.Client{Transport: bearer{token: listener.Secret()}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return ctx, session
}

// The CLI can pass an input that it adds to each tool. The listener drops
// it, so the server gets only the inputs of its tool.
func TestMCPListenerDropsCLIInputs(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	ctx, session := connectListener(t, startTestListener(t, f))
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__search", Arguments: map[string]any{"q": "notes", addedInput: true}})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Equal(t, []string{`search {"q":"notes"}`}, f.gateway.sent())
}

// The listener gives the CLI only the tools of the gateway: it lists the
// offered tools, for the CLI alone to cache, and says that the list does not
// change, passes a call to the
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
	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 2)
	assert.Equal(t, "docs__search", tools.Tools[0].Name)
	// Protocol 2026-07-28 requires cacheScope, and a client such as Claude
	// Code rejects a list without a valid one.
	assert.Equal(t, "private", tools.CacheScope)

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
	require.Error(t, err)
	_, err = session.ListPrompts(ctx, nil)
	require.Error(t, err)
}

// The listener refuses a request with another secret, Host, or path, or
// with an Origin header, and none of them reaches it. Once closed it answers
// 401 to the secret too, and no longer serves.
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
	assert.Equal(t, http.StatusNotFound, post("/other", nil))
	assert.False(t, listener.Reached(), "a refused request does not reach the listener")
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

// The listener answers 413 to headers over 32 KiB, Host included, also past
// the limit of the HTTP server, and serves headers of 32 KiB.
func TestMCPListenerHeaderLimit(t *testing.T) {
	t.Parallel()
	listener := startTestListener(t, newMCPFixture(t))
	// send writes a request whose headers, from Host to the blank line,
	// hold size bytes, and returns the status and the text of the answer.
	send := func(size int) (int, string) {
		conn, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(listener.URL(), "http://"), "/mcp"))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		headers := fmt.Sprintf("Host: 127.0.0.1\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\n"+
			"Accept: application/json, text/event-stream\r\nContent-Length: %d\r\n", listener.Secret(), len(initializeRequest))
		padding := size - len(headers) - len("X-Pad: \r\n")
		headers += "X-Pad: " + strings.Repeat("a", padding) + "\r\n"
		require.Len(t, headers, size)
		// The server can answer before it reads the whole request.
		go func() { _, _ = io.WriteString(conn, "POST /mcp HTTP/1.1\r\n"+headers+"\r\n"+initializeRequest) }()
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		text, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text)
	}
	status, _ := send(32 << 10)
	assert.Equal(t, http.StatusOK, status)
	for _, size := range []int{32<<10 + 1, 256 << 10} {
		status, text := send(size)
		assert.Equal(t, http.StatusRequestEntityTooLarge, status, size)
		assert.Equal(t, "request headers too large\n", text, size)
	}
}

// A call ends when the CLI drops its HTTP request: the gateway's call gets
// the end of its context, and the listener goes on serving.
func TestMCPListenerDisconnect(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.blockNext, f.gateway.released = true, make(chan struct{})
	listener := startTestListener(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.URL(),
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"docs__search","arguments":{}}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+listener.Secret())
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	require.Eventually(t, func() bool { return len(f.gateway.sent()) == 1 }, 10*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-f.gateway.released:
	case <-time.After(10 * time.Second):
		t.Fatal("the call goes on after the CLI dropped its request")
	}

	ctx2, session := connectListener(t, listener)
	result, err := session.CallTool(ctx2, &mcpsdk.CallToolParams{Name: "docs__search"})
	require.NoError(t, err)
	assert.False(t, result.IsError, "the listener goes on serving")
}

// A refused request whose body the client never sends does not hold its
// connection: after more such requests than the listener takes connections
// at once, each refused, a request with the secret is served.
func TestMCPListenerRefusedBodies(t *testing.T) {
	t.Parallel()
	listener := startTestListener(t, newMCPFixture(t))
	address := strings.TrimSuffix(strings.TrimPrefix(listener.URL(), "http://"), "/mcp")
	for n := range maxLoopbackConnections + 1 {
		conn, err := net.Dial("tcp", address)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		// Each request says that a body follows, and none does.
		refused := "Origin: http://127.0.0.1\r\nAuthorization: Bearer " + listener.Secret() + "\r\n"
		if n%2 == 1 {
			refused = ""
		}
		_, err = io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: 127.0.0.1\r\n"+refused+"Content-Length: 1000\r\n\r\n")
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err, "request %d", n)
		_ = resp.Body.Close()
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.URL(), strings.NewReader(initializeRequest))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+listener.Secret())
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}
