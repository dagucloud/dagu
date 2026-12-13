// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
)

// errNoMCPGateway refuses mcp_servers in a run without the MCP gateway,
// such as a run on a worker.
var errNoMCPGateway = errors.New("gateway_unavailable: this run has no MCP gateway; run the DAG locally")

// startMCP makes the start checks of the step's mcp_servers and returns the
// gateway's policy of the attempt, whose tools it adds to the step's
// catalog. The caller closes it when the attempt ends.
func (e *Executor) startMCP(ctx context.Context) (*agenttools.MCPSession, error) {
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.MCPGateway == nil {
		return nil, errNoMCPGateway
	}
	if err := rCtx.MCPGateway.Admit(ctx); err != nil {
		return nil, err
	}
	// A run gets its connections when it declares one, so only an empty
	// mcp_servers runs without them.
	if len(e.step.LLM.MCPServers) > 0 && rCtx.Connections == nil {
		return nil, errNoMCPGateway
	}
	attempt := rCtx.MCPGateway.Attempt()
	servers, err := e.pinMCPTools(ctx, attempt)
	if err != nil {
		attempt.End()
		return nil, err
	}
	session := agenttools.NewMCPSession(ctx, attempt, servers, e.stderr)
	registry, err := e.toolRegistry.WithMCPTools(ctx, e.step.LLM, session)
	if err != nil {
		session.Close(ctx)
		return nil, err
	}
	e.toolRegistry = registry
	return session, nil
}

// pinMCPTools makes the start checks of the step's mcp_servers (Spec 095
// "Tools", "Tool Names"): each connection is connected and its catalog
// readable, each name in tools and unattended is in the catalog, each
// name in unattended is offered, and each offered tool has a name of at
// most 64 characters that no other tool of the step has. It returns each
// server with the catalog that attempt read and the tools offered.
func (e *Executor) pinMCPTools(ctx context.Context, attempt runtime.MCPAttempt) ([]agenttools.MCPServer, error) {
	rCtx := runtime.GetDAGContext(ctx)
	// sources maps each name of the step's catalog to the tool that gives
	// it, for an error that names both.
	sources := make(map[string]string)
	for _, def := range e.toolRegistry.ToolDefinitions() {
		sources[def.Name] = def.Source
	}
	record := runtime.MCPRecordFrom(ctx)
	var pins []agenttools.MCPServer
	for _, server := range e.step.LLM.MCPServers {
		conn, err := rCtx.Connections.Connection(ctx, server.Connection)
		if err != nil {
			return nil, err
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
				return nil, fmt.Errorf("mcp_servers: connection %q lists no tool %q", server.Connection, name)
			}
		}
		for _, name := range server.Unattended {
			if server.Tools != nil && !slices.Contains(server.Tools, name) {
				return nil, fmt.Errorf("mcp_servers: connection %q: unattended names %q, which tools does not offer", server.Connection, name)
			}
		}
		pinned := agenttools.MCPServer{Connection: conn, Catalog: catalog}
		for _, tool := range catalog.Tools {
			if server.Tools != nil && !slices.Contains(server.Tools, tool.Name) {
				continue
			}
			name := server.ToolName(tool.Name)
			source := fmt.Sprintf("the tool %q of mcp:%s", tool.Name, server.Connection)
			if len(name) > ir.MaxToolNameLen {
				return nil, fmt.Errorf("mcp_servers: %s gets the name %q, of %d characters, above the limit of %d",
					source, name, len(name), ir.MaxToolNameLen)
			}
			if other, taken := sources[name]; taken {
				return nil, fmt.Errorf("mcp_servers: the tool name %q comes from both %s and %s", name, other, source)
			}
			sources[name] = source
			pinned.Tools = append(pinned.Tools, agenttools.MCPTool{
				Name:       name,
				Tool:       tool,
				Unattended: slices.Contains(server.Unattended, tool.Name),
			})
		}
		pins = append(pins, pinned)
	}
	return pins, nil
}
