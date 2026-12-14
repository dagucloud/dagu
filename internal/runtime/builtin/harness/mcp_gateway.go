// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// Spec 095, "Loopback Listener": what an attempt of an agent.run step with
// mcp_servers builds around its CLI for the MCP gateway of the step.

// reasonGatewayUnavailable is the reason of an attempt whose CLI did not
// reach the MCP gateway, or whose gateway cannot start.
const reasonGatewayUnavailable = "gateway_unavailable"

// gatewayToolPrefix starts the name that the CLI gives a tool of the MCP
// gateway.
const gatewayToolPrefix = "mcp__" + agenttools.MCPGatewayServerName + "__"

// startGateway starts the MCP gateway of the attempt for the step's
// mcp_servers, whose secret the step's logs mask, and returns its listener
// with the func that ends both. registry is the catalog of the tool bridge,
// or nil, whose names no tool of the gateway may take, and stepLog takes a
// line for each call. It returns no listener when the step has no
// mcp_servers. A stop of the step ends the start as the end of ctx does,
// with the reason interrupted.
func (a *agentHarness) startGateway(ctx context.Context, registry *agenttools.ToolRegistry, stepLog io.Writer) (*agenttools.MCPListener, func(), error) {
	servers := a.step.AgentRun.MCPServers
	if servers == nil {
		return nil, func() {}, nil
	}
	if a.dialect.gatewayMissed == nil {
		return nil, nil, fmt.Errorf("agent.run: this version of Dagu gives the provider %q no MCP gateway", a.step.AgentRun.Provider)
	}
	sources := make(map[string]string)
	for _, tool := range registry.ToolDefinitions() {
		sources[tool.Name] = tool.Source
	}
	session, err := a.startMCP(ctx, servers, sources, stepLog)
	if errors.Is(err, agenttools.ErrNoMCPGateway) {
		return nil, nil, executor.NewAgentError(executor.AgentKindError, 1, reasonGatewayUnavailable, err)
	}
	if err != nil {
		return nil, nil, err
	}
	listener, err := agenttools.StartMCPListener(ctx, session, agenttools.ToolResultMaxBytes(ctx, nil))
	if err != nil {
		session.Close(ctx)
		return nil, nil, executor.NewAgentError(executor.AgentKindError, 1, reasonGatewayUnavailable, err)
	}
	if a.maskSecrets != nil {
		a.maskSecrets(listener.Secret())
	}
	return listener, func() {
		_ = listener.Close()
		session.Close(ctx)
	}, nil
}

// startMCP makes the start checks of the gateway, which a stop of the step
// ends: the attempt then stops waiting for a catalog, whose shared read goes
// on.
func (a *agentHarness) startMCP(ctx context.Context, servers []ir.MCPServer, sources map[string]string, stepLog io.Writer) (*agenttools.MCPSession, error) {
	a.mu.Lock()
	if a.stopRequested {
		a.mu.Unlock()
		return nil, executor.NewAgentError(executor.AgentKindError, 1, reasonInterrupted, context.Canceled)
	}
	startCtx, cancel := context.WithCancel(ctx)
	a.gatewayCancel = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.gatewayCancel = nil
		a.mu.Unlock()
	}()
	session, err := agenttools.StartMCP(startCtx, servers, sources, gatewayToolPrefix, stepLog)
	if err != nil && ctx.Err() == nil && startCtx.Err() != nil {
		return nil, executor.NewAgentError(executor.AgentKindError, 1, reasonInterrupted, err)
	}
	return session, err
}

// gatewayAllowRules returns the allow rule of each tool of gateway, or nil
// when gateway is nil.
func gatewayAllowRules(gateway *agenttools.MCPListener) []string {
	if gateway == nil {
		return nil
	}
	names := gateway.ToolNames()
	rules := make([]string, 0, len(names))
	for _, name := range names {
		rules = append(rules, gatewayToolPrefix+name)
	}
	return rules
}

// claudeGatewayMissed is the gatewayMissed of claude, which needs both its
// event system/init to give the gateway the status connected and the
// gateway to get a request with the secret of the attempt (Spec 091, "Stream
// of claude").
func claudeGatewayMissed(transcript agentTranscript, gateway *agenttools.MCPListener) string {
	switch {
	case !transcript.gatewayConnected:
		return "the CLI did not report the MCP gateway as connected"
	case !gateway.Reached():
		return "the MCP gateway got no request with the secret of the attempt"
	}
	return ""
}
