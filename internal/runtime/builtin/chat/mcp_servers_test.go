// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// A step whose mcp_servers pass the start checks pins the offered tools:
// those in tools, every tool when tools is left out, and none when it is
// empty. It then fails with mcp_calls_not_enabled before any model request.
func TestMCPServersPinned(t *testing.T) {
	t.Parallel()
	gateway := fakeMCPGateway{"docs": catalogOf("search", "read.page"), "tracker": catalogOf("add_comment", "close"), "wiki": catalogOf("edit")}
	step := mcpStep(
		ir.MCPServer{Connection: "docs"},
		ir.MCPServer{Connection: "tracker", Tools: []string{"add_comment"}, Unattended: []string{"add_comment"}},
		ir.MCPServer{Connection: "wiki", Tools: []string{}},
	)
	ctx := mcpContext(t, gateway)

	exec, err := newChatExecutor(ctx, step)
	require.NoError(t, err)
	pins, err := exec.(*Executor).pinMCPTools(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]pinnedTool{
		"docs__search":         {connection: "docs", name: "search", hash: "h-search"},
		"docs__read_page":      {connection: "docs", name: "read.page", hash: "h-read.page"},
		"tracker__add_comment": {connection: "tracker", name: "add_comment", hash: "h-add_comment", unattended: true},
	}, pins)
	require.ErrorIs(t, exec.Run(ctx), errMCPCallsNotEnabled)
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
			assert.NotErrorIs(t, err, errMCPCallsNotEnabled)
		})
	}
}

// A step loaded with an empty mcp_servers offers no MCP tool and still
// stops after its start checks, before any model request.
func TestMCPServersEmptyStops(t *testing.T) {
	t.Parallel()
	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: ask
    action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: Find the release notes., mcp_servers: []}
`))
	require.NoError(t, err)
	ctx := mcpContext(t, fakeMCPGateway{})
	exec, err := newChatExecutor(ctx, dag.Steps[0])
	require.NoError(t, err)
	model := &scriptedProvider{responses: []*llmpkg.ChatResponse{{Content: "done"}}}
	exec.(*Executor).newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) { return model, nil }

	require.ErrorIs(t, exec.Run(ctx), errMCPCallsNotEnabled)
	assert.Empty(t, model.Requests())
}

// A run without the MCP gateway, such as a run on a worker, fails the step
// with gateway_unavailable.
func TestMCPServersWithoutGateway(t *testing.T) {
	t.Parallel()
	ctx := chatRuntimeContext(t, nil)
	exec, err := newChatExecutor(ctx, mcpStep(ir.MCPServer{Connection: "docs"}))
	require.NoError(t, err)
	require.ErrorIs(t, exec.Run(ctx), errNoMCPGateway)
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
func mcpContext(t *testing.T, gateway fakeMCPGateway) context.Context {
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
// with reconnect_required for any other, as for a pending connection.
type fakeMCPGateway map[string]*connection.Catalog

func (fakeMCPGateway) Admit(context.Context) error { return nil }

func (g fakeMCPGateway) Tools(_ context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	if catalog, ok := g[conn.Name]; ok {
		return catalog, nil
	}
	return nil, fmt.Errorf("%w: connection %q: the connection was never connected", broker.ErrReconnectRequired, conn.Name)
}

func catalogOf(names ...string) *connection.Catalog {
	catalog := &connection.Catalog{Service: "mcp", Generation: 1}
	for _, name := range names {
		catalog.Tools = append(catalog.Tools, connection.Tool{Name: name, Hash: "h-" + name})
	}
	return catalog
}
