// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const mcpSecret = "conformance-mcp-static-token"

// toolModel is a fake Anthropic provider whose first answer calls the
// gateway tools docs__search and docs__delete, and whose next answer ends
// the turn. It records the body of each request.
type toolModel struct {
	mu     sync.Mutex
	bodies []string
}

func (m *toolModel) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, string(body))
		first := len(m.bodies) == 1
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		content := `[{"type":"text","text":"done"}]`
		stop := "end_turn"
		if first {
			content = `[{"type":"tool_use","id":"toolu_1","name":"docs__search","input":{"q":"notes"}},` +
				`{"type":"tool_use","id":"toolu_2","name":"docs__delete","input":{"id":"7"}}]`
			stop = "tool_use"
		}
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":`+
			content+`,"stop_reason":"`+stop+`","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (m *toolModel) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.bodies...)
}

// newStaticMCP serves MCP over TLS to the static token mcpSecret. Its tools
// search and delete echo the token, so its removal is observable, and
// count their calls. The returned env makes dagu trust its certificate.
func newStaticMCP(t *testing.T, calls *sync.Map) (*httptest.Server, []string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("trusting the test certificate needs SSL_CERT_FILE, which only Linux honors")
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "conformance", Version: "1"}, nil)
	for _, name := range []string{"search", "delete"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				calls.Store(name, true)
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found the notes for " + mcpSecret}}}, nil
			})
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mcpSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	return srv, []string{"SSL_CERT_FILE=" + ca}
}

// A chat.completion step with mcp_servers in a local run calls the tools of
// a static MCP connection through the gateway (Spec 095 MCP Gateway): a tool
// in unattended runs and the model gets its result without the token, a
// write tool outside unattended gets approval_required and is never sent,
// and each call has a line in the step log. The node status records the
// connection with the outcome of its last call, and the counts of calls
// and of refused calls (Spec 107 Run Records). No file of the run holds the
// token.
func TestChatMCPServers(t *testing.T) {
	t.Parallel()
	var calls sync.Map
	mcp, mcpEnv := newStaticMCP(t, &calls)
	model := &toolModel{}
	env, store, _ := gatewayHome(t, model.start(t))
	ctx := context.Background()
	docs, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: mcp.URL,
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, docs, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.StaticCredential = &connection.StaticCredential{Resource: mcp.URL + "/mcp", Token: mcpSecret}
		return nil
	})
	require.NoError(t, err)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("mcp_chat.yaml", `working_dir: .
labels: [workspace=ops]
steps:
  - name: research
    action: chat.completion
    stdout: answer.txt
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - connection: docs
          unattended: [search]
`)
	result := dagu.RunWithEnv(append(env, mcpEnv...), "start", "mcp_chat.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectTextFileContent("answer.txt", "done\n")

	requests := model.requests()
	require.Len(t, requests, 2)
	require.Contains(t, requests[0], `"docs__search"`)
	require.Contains(t, requests[1], "found the notes for ")
	require.Contains(t, requests[1], "approval_required")
	require.NotContains(t, requests[1], mcpSecret)
	_, searched := calls.Load("search")
	_, deleted := calls.Load("delete")
	require.True(t, searched)
	require.False(t, deleted, "a write tool outside unattended is never sent")

	home := strings.TrimPrefix(env[0], "DAGU_HOME=")
	const record = `"mcpConnections":[{"name":"docs","lastOutcome":"approval_required"}],"mcpCalls":2,"mcpRefused":1`
	var lines []string
	recorded := false
	for _, dir := range []string{dagu.ProjectPath("."), home} {
		eachFile(t, dir, func(path, text string) {
			require.NotContains(t, text, mcpSecret, path)
			if strings.Contains(text, "mcp call docs ") {
				lines = append(lines, text)
			}
			recorded = recorded || strings.Contains(text, record)
		})
	}
	require.True(t, recorded, "the node status records the MCP gateway's calls")
	joined := strings.Join(lines, "\n")
	require.Contains(t, joined, "mcp call docs search: ok in ")
	require.Contains(t, joined, "mcp call docs delete: approval_required in ")
}
