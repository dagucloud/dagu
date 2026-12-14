// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// ErrNoMCPGateway refuses mcp_servers in a run without the MCP gateway, such
// as a workflow test case.
var ErrNoMCPGateway = errors.New("gateway_unavailable: this run has no MCP gateway")

// ToolNaming is how the model or the CLI of a step writes the name of a tool
// of the MCP gateway: Prefix starts it, and it has at most Max characters.
type ToolNaming struct {
	Prefix string
	Max    int
}

// StartMCP makes the start checks of servers, the mcp_servers of the step
// named step, and returns the gateway's policy of the attempt, whose calls
// write their lines to stepLog. sources maps each other tool name of the
// step to the source of the tool, and naming is how the model or the CLI
// writes the name of a tool of the gateway. cli marks a step whose CLI
// reaches the gateway, whose inline entries may use no secret. The caller
// closes the session when the attempt ends.
func StartMCP(ctx context.Context, step string, servers []ir.MCPServer, sources map[string]string, naming ToolNaming, cli bool, stepLog io.Writer) (*MCPSession, error) {
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.MCPGateway == nil {
		return nil, ErrNoMCPGateway
	}
	// Only an entry that names a connection needs the run's gateway, which
	// on a worker is the coordinator's: the step serves an inline entry in
	// its own process.
	if slices.ContainsFunc(servers, func(s ir.MCPServer) bool { return !s.Inline() }) {
		if err := rCtx.MCPGateway.Admit(ctx); err != nil {
			return nil, err
		}
		// A run gets its connections when it declares one.
		if rCtx.Connections == nil {
			return nil, ErrNoMCPGateway
		}
	}
	attempt := newInlineAttempt(rCtx.MCPGateway.Attempt(step), cli)
	pinned, err := PinMCPServers(ctx, attempt, servers, sources, naming)
	if err != nil {
		attempt.End()
		return nil, err
	}
	return NewMCPSession(ctx, attempt, pinned, stepLog), nil
}

// PinMCPServers makes the start checks of servers (Spec 095 "Tools", "Tool
// Names"): each connection is connected and its catalog readable, the url
// and the headers of each inline entry resolve and its server lists its
// tools, each name in tools and unattended is in the catalog, each name in
// unattended is offered, and each offered tool has a name that no other tool
// of the step has and that naming accepts. sources maps each other tool name
// of the step to its source. It returns each server with the catalog that
// attempt read and the tools offered.
func PinMCPServers(ctx context.Context, attempt runctx.MCPAttempt, servers []ir.MCPServer, sources map[string]string, naming ToolNaming) ([]MCPServer, error) {
	// taken maps each name of the step's tools to the tool that gives it,
	// for an error that names both.
	taken := make(map[string]string, len(sources))
	maps.Copy(taken, sources)
	record := runtime.MCPRecordFrom(ctx)
	attended, _ := attempt.(runctx.MCPAttendedTools)
	var pins []MCPServer
	for _, server := range servers {
		conn, err := mcpServerConnection(ctx, attempt, server)
		if err != nil {
			return nil, err
		}
		// what names the server in an error.
		what := fmt.Sprintf("connection %q", conn.Name)
		if server.Inline() {
			what = fmt.Sprintf("inline entry %q", conn.Name)
		}
		catalog, err := attempt.Tools(ctx, conn)
		if err != nil {
			record.Started(conn.Name, "", err)
			return nil, fmt.Errorf("mcp_servers: %w", err)
		}
		// A connection changed since the listing fails its calls, so its
		// account is left out rather than failing the start.
		account, err := attempt.Account(ctx, conn, catalog.Generation)
		if err != nil {
			logger.Debug(ctx, "Failed to read the account of an MCP connection", tag.Name(conn.Name), tag.Error(err))
		}
		record.Started(conn.Name, account, nil)
		listed := func(name string) bool {
			return slices.ContainsFunc(catalog.Tools, func(t connection.Tool) bool { return t.Name == name })
		}
		for _, name := range slices.Concat(server.Tools, server.Unattended) {
			if !listed(name) {
				return nil, fmt.Errorf("mcp_servers: %s lists no tool %q", what, name)
			}
		}
		for _, name := range server.Unattended {
			if server.Tools != nil && !slices.Contains(server.Tools, name) {
				return nil, fmt.Errorf("mcp_servers: %s: unattended names %q, which tools does not offer", what, name)
			}
		}
		pinned := MCPServer{Connection: conn, Catalog: catalog}
		for _, tool := range catalog.Tools {
			if server.Tools != nil && !slices.Contains(server.Tools, tool.Name) {
				continue
			}
			name := server.ToolName(tool.Name)
			source := fmt.Sprintf("the tool %q of mcp:%s", tool.Name, conn.Name)
			if written := naming.Prefix + name; len(written) > naming.Max {
				return nil, fmt.Errorf("mcp_servers: %s gets the name %q, of %d characters, above the limit of %d",
					source, written, len(written), naming.Max)
			}
			if other, ok := taken[name]; ok {
				return nil, fmt.Errorf("mcp_servers: the tool name %q comes from both %s and %s", name, other, source)
			}
			taken[name] = source
			pinned.Tools = append(pinned.Tools, MCPTool{
				Name:       name,
				Tool:       tool,
				Unattended: slices.Contains(server.Unattended, tool.Name) && (attended == nil || !attended.Attended(conn, tool.Name)),
			})
		}
		pins = append(pins, pinned)
	}
	return pins, nil
}

// mcpServerConnection returns the connection of server in the run's
// project, or, for an inline entry, the one that stands for it in attempt,
// which StartMCP gives.
func mcpServerConnection(ctx context.Context, attempt runctx.MCPAttempt, server ir.MCPServer) (*connection.Connection, error) {
	if !server.Inline() {
		return runtime.GetDAGContext(ctx).Connections.Connection(ctx, server.Connection)
	}
	inline, ok := attempt.(*inlineAttempt)
	if !ok {
		return nil, fmt.Errorf("mcp_servers: inline entry %q: %w", server.Name, ErrNoMCPGateway)
	}
	return inline.open(ctx, server)
}
