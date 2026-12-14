// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
)

// startMCP makes the start checks of the step's mcp_servers and returns the
// gateway's policy of the attempt, whose tools it adds to the step's
// catalog. The caller closes it when the attempt ends.
func (e *Executor) startMCP(ctx context.Context) (*agenttools.MCPSession, error) {
	// sources maps each name of the step's catalog to the tool that gives
	// it, for an error that names both.
	sources := make(map[string]string)
	for _, def := range e.toolRegistry.ToolDefinitions() {
		sources[def.Name] = def.Source
	}
	session, err := agenttools.StartMCP(ctx, e.step.Name, e.step.LLM.MCPServers, sources, agenttools.ToolNaming{Max: ir.MaxToolNameLen}, false, e.stderr)
	if err != nil {
		return nil, err
	}
	registry, err := e.toolRegistry.WithMCPTools(ctx, e.step.LLM, session)
	if err != nil {
		session.Close(ctx)
		return nil, err
	}
	e.toolRegistry = registry
	return session, nil
}
