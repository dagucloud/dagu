// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

var (
	// errMCPCallsNotEnabled ends a step with mcp_servers once its start
	// checks pass: this release checks the servers but calls no tool (Spec
	// 095 "Status").
	errMCPCallsNotEnabled = errors.New("mcp_calls_not_enabled: this version of Dagu checks mcp_servers when a step starts, but does not call MCP tools yet; remove mcp_servers to run the step")
	// errNoMCPGateway refuses mcp_servers in a run without the MCP gateway,
	// such as a run on a worker.
	errNoMCPGateway = errors.New("gateway_unavailable: this run has no MCP gateway; run the DAG locally")
)

// pinnedTool is a tool that the gateway offers for a whole attempt, under
// the name that the model sees.
type pinnedTool struct {
	connection string
	// name is the tool's name on the server.
	name string
	// hash covers the description, the input schema, and the annotations.
	hash       string
	unattended bool
}

// pinMCPTools makes the start checks of the step's mcp_servers (Spec 095
// "Tools", "Tool Names"): each connection is connected and its catalog
// readable, each name in tools and unattended is in the catalog, each
// name in unattended is offered, and each offered tool has a name of at
// most 64 characters that no other tool of the step has. It returns the
// offered tools by the name that the model sees.
func (e *Executor) pinMCPTools(ctx context.Context) (map[string]pinnedTool, error) {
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
	// sources maps each name of the step's catalog to the tool that gives
	// it, for an error that names both.
	sources := make(map[string]string)
	for _, def := range e.toolRegistry.ToolDefinitions() {
		sources[def.Name] = def.Source
	}
	pins := make(map[string]pinnedTool)
	for _, server := range e.step.LLM.MCPServers {
		conn, err := rCtx.Connections.Connection(ctx, server.Connection)
		if err != nil {
			return nil, err
		}
		catalog, err := rCtx.MCPGateway.Tools(ctx, conn)
		if err != nil {
			return nil, fmt.Errorf("mcp_servers: %w", err)
		}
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
			pins[name] = pinnedTool{
				connection: server.Connection,
				name:       tool.Name,
				hash:       tool.Hash,
				unattended: slices.Contains(server.Unattended, tool.Name),
			}
		}
	}
	return pins, nil
}
