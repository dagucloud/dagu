// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHTTPHandlerModernDiscoveryAndToolsListAreStateless(t *testing.T) {
	server := httptest.NewServer(NewHTTPHandler(nil))
	t.Cleanup(server.Close)

	const version = modernMCPProtocolVersion
	discovery := postProtocolRoutingRequest(t, server.URL, version, "", "server/discover", nil)
	require.Equal(t, http.StatusOK, discovery.StatusCode)
	require.Empty(t, discovery.Header.Get("Mcp-Session-Id"))
	discoveryResult := readProtocolRoutingResponse(t, discovery)
	require.Equal(t, "2.0", discoveryResult["jsonrpc"])
	require.Equal(t, "server/discover", discoveryResult["id"])
	result, ok := discoveryResult["result"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "complete", result["resultType"])
	supported, ok := result["supportedVersions"].([]any)
	require.True(t, ok)
	require.Contains(t, supported, version)

	tools := postProtocolRoutingRequest(t, server.URL, version, "", "tools/list", nil)
	require.Equal(t, http.StatusOK, tools.StatusCode)
	require.Empty(t, tools.Header.Get("Mcp-Session-Id"))
	toolsResult := readProtocolRoutingResponse(t, tools)
	require.Equal(t, "2.0", toolsResult["jsonrpc"])
	require.Equal(t, "tools/list", toolsResult["id"])
	toolsPayload, ok := toolsResult["result"].(map[string]any)
	require.True(t, ok)
	listedTools, ok := toolsPayload["tools"].([]any)
	require.True(t, ok)
	require.Len(t, listedTools, 3)
	names := make([]string, 0, len(listedTools))
	for _, tool := range listedTools {
		toolObject, ok := tool.(map[string]any)
		require.True(t, ok)
		name, ok := toolObject["name"].(string)
		require.True(t, ok)
		names = append(names, name)
	}
	require.ElementsMatch(t, []string{"dagu_read", "dagu_execute", "dagu_change"}, names)
}

func TestHTTPHandlerPreservesLegacyStatefulSession(t *testing.T) {
	server := httptest.NewServer(NewHTTPHandler(nil))
	t.Cleanup(server.Close)

	initialize := map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "dagu-legacy-routing-test", "version": "1.0.0"},
	}
	response := postProtocolRoutingRequest(t, server.URL, "", "", "initialize", initialize)
	require.Equal(t, http.StatusOK, response.StatusCode)
	sessionID := response.Header.Get("Mcp-Session-Id")
	require.NotEmpty(t, sessionID)
	initialized := readProtocolRoutingResponse(t, response)
	initializeResult, ok := initialized["result"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "2025-11-25", initializeResult["protocolVersion"])

	notification := postProtocolRoutingRequest(t, server.URL, "2025-11-25", sessionID, "notifications/initialized", nil)
	require.Equal(t, http.StatusAccepted, notification.StatusCode)
	require.NoError(t, notification.Body.Close())

	tools := postProtocolRoutingRequest(t, server.URL, "2025-11-25", sessionID, "tools/list", nil)
	require.Equal(t, http.StatusOK, tools.StatusCode)
	// The SDK returns the session ID on initialization, not necessarily
	// on every later response. Prove continuity by using it again.
	if returned := tools.Header.Get("Mcp-Session-Id"); returned != "" {
		require.Equal(t, sessionID, returned)
	}
	toolsResult := readProtocolRoutingResponse(t, tools)
	payload, ok := toolsResult["result"].(map[string]any)
	require.True(t, ok)
	listedTools, ok := payload["tools"].([]any)
	require.True(t, ok)
	require.Len(t, listedTools, 3)
	again := postProtocolRoutingRequest(t, server.URL, "2025-11-25", sessionID, "tools/list", nil)
	require.Equal(t, http.StatusOK, again.StatusCode)
	againResult := readProtocolRoutingResponse(t, again)
	require.Equal(t, "tools/list", againResult["id"])
	require.NotNil(t, againResult["result"])
}

func postProtocolRoutingRequest(t *testing.T, endpoint, version, sessionID, method string, params map[string]any) *http.Response {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	if version == modernMCPProtocolVersion {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    version,
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "dagu-modern-routing-test", "version": "1.0.0"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	if !strings.HasPrefix(method, "notifications/") {
		payload["id"] = method
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	request, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Method", method)
	if version != "" {
		request.Header.Set("Mcp-Protocol-Version", version)
	}
	if sessionID != "" {
		request.Header.Set("Mcp-Session-Id", sessionID)
	}

	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	require.NoError(t, err)
	return response
}

func readProtocolRoutingResponse(t *testing.T, response *http.Response) map[string]any {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	if strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(line, "data: ") {
				body = []byte(strings.TrimSpace(strings.TrimPrefix(line, "data: ")))
				break
			}
		}
	}
	var payload map[string]any
	require.NoError(t, json.Unmarshal(body, &payload), string(body))
	return payload
}
