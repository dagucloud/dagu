// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	namespacepkg "github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// docsToken is the static token of the mcp connection docs.
const docsToken = "mcp-conformance-docs-token"

// addDocs adds to the project the static mcp connection docs, whose server
// serves the tools search and delete over TLS and counts the calls of
// delete. The env of the project trusts its certificate.
func addDocs(t *testing.T, p *project, deletes *atomic.Int32) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("trusting the test certificate needs SSL_CERT_FILE, which only Linux honors")
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "conformance", Version: "1"}, nil)
	for _, name := range []string{"search", "delete"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				if name == "delete" {
					deletes.Add(1)
				}
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found the notes"}}}, nil
			})
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+docsToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	p.env = append(p.env, "SSL_CERT_FILE="+ca)

	ctx := context.Background()
	store, err := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(p.home, "data")}}).ConnectionStore()
	require.NoError(t, err)
	docs, err := store.Create(ctx, &connection.Connection{
		Workspace: namespacepkg.DefaultName, Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: srv.URL,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, docs, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.StaticCredential = &connection.StaticCredential{Resource: srv.URL + "/mcp", Token: docsToken}
		return nil
	})
	require.NoError(t, err)
}

// gatewaySecret checks the MCP config of attempt n of claude, which has the
// one server dagu_gateway on the loopback address with a bearer secret of 32
// random bytes, and returns the secret. It removes the copy of the config
// that the fake keeps.
func gatewaySecret(t *testing.T, p *project, n int) string {
	t.Helper()
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	name := fmt.Sprintf("mcp.%d.json", n)
	require.NoError(t, json.Unmarshal([]byte(p.file(name)), &config))
	require.Len(t, config.MCPServers, 1)
	server := config.MCPServers["dagu_gateway"]
	require.Equal(t, "http", server.Type)
	require.Regexp(t, bridgeURL, server.URL)
	secret, ok := strings.CutPrefix(server.Headers["Authorization"], "Bearer ")
	require.True(t, ok)
	require.Regexp(t, bridgeSecret, secret)
	require.NoError(t, fileutil.Remove(p.dagu.ProjectPath(name)))
	return secret
}

// An agent.run step of claude with mcp_servers in a local run reaches the
// tools of its MCP connections through the MCP gateway (Spec 095 "Loopback
// Listener", Spec 091 "Flags of the claude provider"). Each attempt gets the
// server dagu_gateway with a new secret, which no argument or variable of
// the CLI holds and no file of the run keeps, and the CLI allows each
// offered tool as mcp__dagu_gateway__<name>. The first attempt reports the
// server as connected but sends it no request, and fails with
// gateway_unavailable; the retry calls the tools: a tool in unattended runs,
// a write tool outside it gets approval_required and is never sent, and a
// name that the gateway does not offer gets tool_not_offered.
func TestMCPGateway(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	var deletes atomic.Int32
	addDocs(t, p, &deletes)
	result := p.start("gateway.yaml")
	result.ExpectExitCode(0)
	require.Equal(t, 2, p.attempts())
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, "agent attempt ended error (gateway_unavailable)")

	for n := 1; n <= 2; n++ {
		flags := toolFlags(t, p.argv(n))
		require.Equal(t, []string{"--tools", "", "--allowedTools"}, flags[:3])
		require.ElementsMatch(t, []string{"mcp__dagu_gateway__docs__search", "mcp__dagu_gateway__docs__delete"}, flags[3:])
	}
	first, second := gatewaySecret(t, p, 1), gatewaySecret(t, p, 2)
	require.NotEqual(t, first, second, "each attempt has its own secret")

	var gateway struct {
		Calls []struct {
			Name    string `json:"name"`
			IsError bool   `json:"isError"`
			Text    string `json:"text"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &gateway))
	require.Len(t, gateway.Calls, 3)
	require.False(t, gateway.Calls[0].IsError, gateway.Calls[0].Text)
	require.Equal(t, "found the notes", gateway.Calls[0].Text)
	require.True(t, gateway.Calls[1].IsError)
	require.Contains(t, gateway.Calls[1].Text, "approval_required")
	require.True(t, gateway.Calls[2].IsError)
	require.Equal(t, `Error: tool_not_offered: the MCP gateway offers no tool "nothing"`, gateway.Calls[2].Text)
	require.Zero(t, deletes.Load(), "a write tool outside unattended is never sent")

	node := p.node("gateway", "review")
	require.Contains(t, p.stream(node), "gateway secret *")
	p.dagu.ExpectFileContains("review.err", "gateway secret *")
	for _, secret := range []string{first, second, docsToken} {
		require.NotContains(t, output, secret)
		p.expectNotInFiles(secret)
	}
}

// A harness.run step of claude with mcp_servers in a local run reaches the
// tools of its MCP connections through the MCP gateway, as an agent.run step
// does (Spec 067 "MCP servers"). Each attempt starts with --strict-mcp-config,
// the server dagu_gateway with a new secret, and the allow rule of each
// offered tool. The first execution exits with 0 without a request to the gateway,
// so it fails with gateway_unavailable and starts no fallback attempt; the
// retry calls the tools under the policy of the gateway.
func TestHarnessRunMCPGateway(t *testing.T) {
	t.Parallel()
	p := newProject(t, "claude")
	var deletes atomic.Int32
	addDocs(t, p, &deletes)
	result := p.start("harness_gateway.yaml")
	result.ExpectExitCode(0)
	require.Equal(t, 2, p.attempts())
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, "gateway_unavailable")

	for n := 1; n <= 2; n++ {
		args := p.argv(n)
		// The allowed tools run up to the next flag.
		end := 4 + slices.IndexFunc(args[4:], func(arg string) bool { return strings.HasPrefix(arg, "-") })
		require.Equal(t, 6, end, "the MCP flags go before every other argument in %q", args)
		require.Equal(t, "--strict-mcp-config", args[0])
		require.Equal(t, "--mcp-config", args[1])
		require.Equal(t, "--allowedTools", args[3])
		require.ElementsMatch(t, []string{"mcp__dagu_gateway__docs__search", "mcp__dagu_gateway__docs__delete"}, args[4:end])
	}
	first, second := gatewaySecret(t, p, 1), gatewaySecret(t, p, 2)
	require.NotEqual(t, first, second, "each attempt has its own secret")

	var gateway struct {
		Calls []struct {
			IsError bool   `json:"isError"`
			Text    string `json:"text"`
		} `json:"calls"`
	}
	require.NoError(t, json.Unmarshal([]byte(p.file("bridge.json")), &gateway))
	require.Len(t, gateway.Calls, 3)
	require.Equal(t, "found the notes", gateway.Calls[0].Text)
	require.Contains(t, gateway.Calls[1].Text, "approval_required")
	require.Contains(t, gateway.Calls[2].Text, "tool_not_offered")
	require.Zero(t, deletes.Load(), "a write tool outside unattended is never sent")

	node := p.node("harness_gateway", "review")
	require.Equal(t, 1, node.RetryCount, "the retry, not the fallback, made the second attempt")
	require.Len(t, node.MCPConnections, 1)
	require.Equal(t, "docs", node.MCPConnections[0].Name, "the node records the connection of mcp_servers")
	p.dagu.ExpectFileContains("review.err", "gateway secret *")
	for _, secret := range []string{first, second, docsToken} {
		require.NotContains(t, output, secret)
		p.expectNotInFiles(secret)
	}
}
