// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// A step whose mcp_servers pass the start checks pins the offered tools:
// those in tools, every tool when tools is left out, and none when it is
// empty.
func TestMCPServersPinned(t *testing.T) {
	t.Parallel()
	gateway := fakeMCPGateway{"docs": catalogOf("search", "read.page"), "tracker": catalogOf("add_comment", "close"), "wiki": catalogOf("edit")}
	step := mcpStep(
		ir.MCPServer{Connection: "docs"},
		ir.MCPServer{Connection: "tracker", Tools: []string{"add_comment"}, Unattended: []string{"add_comment"}},
		ir.MCPServer{Connection: "wiki", Tools: []string{}},
	)
	ctx := mcpContext(t, gateway)

	servers, err := agenttools.PinMCPServers(ctx, gateway, step.LLM.MCPServers, nil, agenttools.ToolNaming{Max: ir.MaxToolNameLen})
	require.NoError(t, err)
	pinned := make(map[string][]string)
	for _, server := range servers {
		pinned[server.Connection.Name] = []string{}
		for _, tool := range server.Tools {
			pinned[server.Connection.Name] = append(pinned[server.Connection.Name], fmt.Sprintf("%s=%s:%s:%t", tool.Name, tool.Tool.Name, tool.Tool.Hash, tool.Unattended))
		}
	}
	assert.Equal(t, map[string][]string{
		"docs":    {"docs__search=search:h-search:false", "docs__read_page=read.page:h-read.page:false"},
		"tracker": {"tracker__add_comment=add_comment:h-add_comment:true"},
		"wiki":    {},
	}, pinned)
}

// The model calls a tool of the gateway: the gateway sends the call, the
// model gets its result, the step log has its line, and the record names
// the tool's source mcp:<connection>.
func TestMCPServersCall(t *testing.T) {
	t.Parallel()
	ctx := mcpContext(t, fakeMCPGateway{"docs": catalogOf("search")})
	exec, err := newChatExecutor(ctx, mcpStep(ir.MCPServer{Connection: "docs", Unattended: []string{"search"}}))
	require.NoError(t, err)
	var stderr strings.Builder
	exec.SetStderr(&stderr)
	exec.SetStdout(io.Discard)
	model := &scriptedProvider{responses: []*llmpkg.ChatResponse{
		{ToolCalls: []llmpkg.ToolCall{{ID: "call-1", Type: "function", Function: llmpkg.ToolCallFunction{Name: "docs__search", Arguments: `{"q":"notes"}`}}}},
		{Content: "Found it."},
	}}
	exec.(*Executor).newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) { return model, nil }

	require.NoError(t, exec.Run(ctx))
	requests := model.Requests()
	require.Len(t, requests, 2)
	require.Len(t, requests[0].Tools, 1)
	assert.Equal(t, "docs__search", requests[0].Tools[0].Function.Name)
	last := requests[1].Messages[len(requests[1].Messages)-1]
	assert.Equal(t, `search answered {"q":"notes"}`, last.Content)
	assert.Contains(t, stderr.String(), "mcp call docs search: ok in ")
	assert.Equal(t, "mcp:docs", exec.(*Executor).GetToolDefinitions()[0].Source)
}

// A tool that the attempt of the gateway needs an approval for, as on a
// worker where another step of the name does not let it run unattended, is
// refused with approval_required whatever the step's unattended names.
func TestMCPServersAttended(t *testing.T) {
	t.Parallel()
	ctx := mcpContext(t, attendedGateway{fakeMCPGateway{"docs": catalogOf("search")}})
	exec, err := newChatExecutor(ctx, mcpStep(ir.MCPServer{Connection: "docs", Unattended: []string{"search"}}))
	require.NoError(t, err)
	var stderr strings.Builder
	exec.SetStderr(&stderr)
	exec.SetStdout(io.Discard)
	model := &scriptedProvider{responses: []*llmpkg.ChatResponse{
		{ToolCalls: []llmpkg.ToolCall{{ID: "call-1", Type: "function", Function: llmpkg.ToolCallFunction{Name: "docs__search", Arguments: `{}`}}}},
		{Content: "Done."},
	}}
	exec.(*Executor).newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) { return model, nil }

	require.NoError(t, exec.Run(ctx))
	requests := model.Requests()
	require.Len(t, requests, 2)
	assert.Contains(t, requests[1].Messages[len(requests[1].Messages)-1].Content, "approval_required")
	assert.Contains(t, stderr.String(), "mcp call docs search: approval_required in ")
}

// Each failed start check fails the step before any model request, naming
// the tool or both sources of a name.
func TestMCPServersStartFailures(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 60)
	tests := []struct {
		name    string
		server  ir.MCPServer
		gateway fakeMCPGateway
		// toolDAG names a tool DAG of the step, when not empty.
		toolDAG string
		wantErr string
	}{
		{
			name:    "Pending",
			server:  ir.MCPServer{Connection: "docs"},
			gateway: fakeMCPGateway{},
			wantErr: `reconnect required: connection "docs": the connection was never connected`,
		},
		{
			name:    "ToolNotListed",
			server:  ir.MCPServer{Connection: "docs", Tools: []string{"search", "delete"}},
			gateway: fakeMCPGateway{"docs": catalogOf("search")},
			wantErr: `connection "docs" lists no tool "delete"`,
		},
		{
			name:    "UnattendedNotListed",
			server:  ir.MCPServer{Connection: "docs", Unattended: []string{"delete"}},
			gateway: fakeMCPGateway{"docs": catalogOf("search")},
			wantErr: `connection "docs" lists no tool "delete"`,
		},
		{
			name:    "UnattendedNotOffered",
			server:  ir.MCPServer{Connection: "docs", Tools: []string{}, Unattended: []string{"search"}},
			gateway: fakeMCPGateway{"docs": catalogOf("search")},
			wantErr: `unattended names "search", which tools does not offer`,
		},
		{
			name:    "TooLong",
			server:  ir.MCPServer{Connection: "docs"},
			gateway: fakeMCPGateway{"docs": catalogOf(long)},
			wantErr: fmt.Sprintf(`the tool %q of mcp:docs gets the name "docs__%s", of 66 characters, above the limit of 64`, long, long),
		},
		{
			name:    "SameName",
			server:  ir.MCPServer{Connection: "docs"},
			gateway: fakeMCPGateway{"docs": catalogOf("read.page", "read_page")},
			wantErr: `the tool name "docs__read_page" comes from both the tool "read.page" of mcp:docs and the tool "read_page" of mcp:docs`,
		},
		{
			name:    "DAGTool",
			server:  ir.MCPServer{Connection: "docs"},
			gateway: fakeMCPGateway{"docs": catalogOf("search")},
			toolDAG: "docs__search",
			wantErr: `the tool name "docs__search" comes from both dag:docs__search and the tool "search" of mcp:docs`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := mcpContext(t, tt.gateway)
			step := mcpStep(tt.server)
			if tt.toolDAG != "" {
				runtime.GetDAGContext(ctx).DAG.LocalDAGs = map[string]*ir.DAG{tt.toolDAG: {Name: tt.toolDAG}}
				step.LLM.ToolEntries = listedTools(tt.toolDAG)
			}
			exec, err := newChatExecutor(ctx, step)
			require.NoError(t, err)
			err = exec.Run(ctx)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A step loaded with an empty mcp_servers makes its start checks, offers no
// MCP tool, and runs.
func TestMCPServersEmpty(t *testing.T) {
	t.Parallel()
	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: ask
    action: chat.completion
    with: {provider: openai, model: gpt-5, stream: false, prompt: Find the release notes., mcp_servers: []}
`))
	require.NoError(t, err)
	ctx := mcpContext(t, fakeMCPGateway{})
	exec, err := newChatExecutor(ctx, dag.Steps[0])
	require.NoError(t, err)
	exec.SetStdout(io.Discard)
	model := &scriptedProvider{responses: []*llmpkg.ChatResponse{{Content: "done"}}}
	exec.(*Executor).newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) { return model, nil }

	require.NoError(t, exec.Run(ctx))
	require.Len(t, model.Requests(), 1)
	assert.Empty(t, model.Requests()[0].Tools)
}

// A run without the MCP gateway, such as a workflow test case, fails the step
// with gateway_unavailable.
func TestMCPServersWithoutGateway(t *testing.T) {
	t.Parallel()
	ctx := chatRuntimeContext(t, nil)
	exec, err := newChatExecutor(ctx, mcpStep(ir.MCPServer{Connection: "docs"}))
	require.NoError(t, err)
	require.ErrorIs(t, exec.Run(ctx), agenttools.ErrNoMCPGateway)
}

// An inline entry runs from the DAG file alone, with no connection and
// under a gateway that refuses every step, as a worker's does under a
// coordinator that serves no MCP gateway: the step resolves its url and
// headers, lists the server's tools, and the model calls one, whose result
// has the secret in the header and the url past its host masked. A secret
// may hold the text of a reference. A server that rejects the headers fails
// the step when it starts with auth_rejected, and so does a reference with
// no value, naming it.
func TestMCPServersInline(t *testing.T) {
	t.Parallel()
	const token, path = "tok-${inline}-123", "path-secret-456"
	var calls atomic.Int32
	server := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			calls.Add(1)
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found with " + token + " at " + path}}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "key="+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	inline := ir.MCPServer{
		Name:       "docs",
		URL:        srv.URL + "/${DOCS_PATH}",
		Headers:    map[string]string{"x-api-key": "key=${DOCS_TOKEN}"},
		Unattended: []string{"search"},
	}
	run := func(t *testing.T, sent string, server ir.MCPServer) (*scriptedProvider, string, error) {
		t.Helper()
		// The run declares no connection.
		ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "release"}, "run-1", "/tmp/log",
			runctx.WithMCPGateway(refusingMCPGateway{}), runctx.WithSecrets([]string{"DOCS_TOKEN=" + sent}), runctx.WithEnvVars("DOCS_PATH="+path))
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
		exec, err := newChatExecutor(ctx, mcpStep(server))
		require.NoError(t, err)
		var stderr strings.Builder
		exec.SetStderr(&stderr)
		exec.SetStdout(io.Discard)
		model := &scriptedProvider{responses: []*llmpkg.ChatResponse{
			{ToolCalls: []llmpkg.ToolCall{{ID: "call-1", Type: "function", Function: llmpkg.ToolCallFunction{Name: "docs__search", Arguments: `{}`}}}},
			{Content: "Found it."},
		}}
		exec.(*Executor).newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) { return model, nil }
		err = exec.Run(ctx)
		if err == nil {
			assert.Equal(t, "mcp:docs", exec.(*Executor).GetToolDefinitions()[0].Source)
		}
		return model, stderr.String(), err
	}

	t.Run("Call", func(t *testing.T) {
		model, stepLog, err := run(t, token, inline)
		require.NoError(t, err)
		requests := model.Requests()
		require.Len(t, requests, 2)
		require.Len(t, requests[0].Tools, 1)
		assert.Equal(t, "docs__search", requests[0].Tools[0].Function.Name)
		result := requests[1].Messages[len(requests[1].Messages)-1].Content
		assert.Equal(t, "found with ******* at *******", result)
		assert.Contains(t, stepLog, "mcp call docs search: ok in ")
	})

	t.Run("Rejected", func(t *testing.T) {
		before := calls.Load()
		model, _, err := run(t, "wrong-token", inline)
		require.ErrorContains(t, err, `inline entry "docs": auth_rejected`)
		assert.Empty(t, model.Requests())
		assert.Equal(t, before, calls.Load())
	})

	t.Run("Unresolved", func(t *testing.T) {
		unset := inline
		unset.Headers = map[string]string{"x-api-key": "${DOCS_UNSET}"}
		model, _, err := run(t, token, unset)
		require.ErrorContains(t, err, `inline entry "docs": headers.x-api-key: the reference ${DOCS_UNSET} has no value`)
		assert.Empty(t, model.Requests())
	})
}

func mcpStep(servers ...ir.MCPServer) ir.Step {
	return ir.Step{
		Name:     "ask",
		LLM:      &ir.LLMConfig{Provider: "openai", Model: "gpt-5", MCPServers: servers},
		Messages: []ir.PromptMessage{{Role: ir.LLMRoleUser, Content: "Find the release notes."}},
	}
}

// mcpContext returns the context of a run whose MCP gateway is gateway and
// whose connections are mcp connections of every name.
func mcpContext(t *testing.T, gateway runtime.MCPGateway) context.Context {
	t.Helper()
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "release"}, "run-1", "/tmp/log",
		runctx.WithConnections(mcpConnections{}), runctx.WithMCPGateway(gateway))
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
}

// mcpConnections hands out an mcp connection of each name.
type mcpConnections struct{ runtime.Connections }

func (mcpConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	return &connection.Connection{Workspace: "ops", Name: name, Provider: connection.ProviderMCP}, nil
}

// fakeMCPGateway serves a catalog of each connection it holds, and fails
// with reconnect_required for any other, as for a pending connection. It
// is also the gateway of each of its attempts.
type fakeMCPGateway map[string]*connection.Catalog

// refusingMCPGateway is a gateway that refuses every step and lists no
// server.
type refusingMCPGateway struct{ fakeMCPGateway }

func (refusingMCPGateway) Admit(context.Context) error {
	return errors.New("gateway_unavailable: the gateway refuses every step")
}

func (g refusingMCPGateway) Attempt(string) runtime.MCPAttempt { return g }

func (fakeMCPGateway) Admit(context.Context) error { return nil }

func (g fakeMCPGateway) Attempt(string) runtime.MCPAttempt { return g }

func (fakeMCPGateway) End() {}

func (g fakeMCPGateway) Tools(_ context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	if catalog, ok := g[conn.Name]; ok {
		return catalog, nil
	}
	return nil, fmt.Errorf("%w: connection %q: the connection was never connected", broker.ErrReconnectRequired, conn.Name)
}

// Account names the account after the connection.
func (fakeMCPGateway) Account(_ context.Context, conn *connection.Connection, _ int64) (string, error) {
	return conn.Name + "@example.com", nil
}

func (fakeMCPGateway) Check(context.Context, *connection.Connection, int64) error { return nil }

// Call answers with the tool's name and the arguments it got.
func (fakeMCPGateway) Call(_ context.Context, _ *connection.Connection, _ int64, tool string, args json.RawMessage) (*runtime.MCPResult, error) {
	return &runtime.MCPResult{Text: tool + " answered " + string(args)}, nil
}

// attendedGateway is a fakeMCPGateway whose attempts need an approval for
// every tool.
type attendedGateway struct{ fakeMCPGateway }

func (g attendedGateway) Attempt(string) runtime.MCPAttempt { return g }

func (attendedGateway) Attended(*connection.Connection, string) bool { return true }

func catalogOf(names ...string) *connection.Catalog {
	catalog := &connection.Catalog{Service: "mcp", Generation: 1}
	for _, name := range names {
		catalog.Tools = append(catalog.Tools, connection.Tool{Name: name, Hash: "h-" + name})
	}
	return catalog
}
