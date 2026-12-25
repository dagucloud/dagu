// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
)

// Spec 095 "CLIs": a local ACP agent of harness.run or agent.run reaches the
// MCP gateway of the attempt as an HTTP MCP server of session/new and
// session/load.

// errACPGateway marks the failures of an ACP attempt whose agent cannot reach
// the MCP gateway; agent.run gives them the reason gateway_unavailable.
var errACPGateway = errors.New(reasonGatewayUnavailable)

// acpToolCLI gives the tools of the gateway the names that an ACP agent
// reports for the tools of an MCP server, with no length limit.
var acpToolCLI = &agentcli.CLI{MCP: &agentcli.MCP{Prefix: func(server string) string { return "mcp__" + server + "__" }, MaxToolName: 1 << 20}}

// acpGateway is the MCP gateway of one attempt of an ACP agent.
type acpGateway struct {
	listener *agenttools.MCPListener
	close    func()
}

// mcpServers returns the mcp_servers of the step, or nil for none. A
// correction of a typed reply of agent.run reaches none.
func (e *harnessExecutor) mcpServers() []ir.MCPServer {
	if e.step.AgentRun != nil {
		if e.correction != "" {
			return nil
		}
		return e.step.AgentRun.MCPServers
	}
	return e.step.HarnessMCPServers
}

// startACPGateway starts the MCP gateway of an attempt of cfg for the
// mcp_servers of the step, or returns nil when the step has none. Its error
// ends the step with no fallback attempt.
func (e *harnessExecutor) startACPGateway(ctx context.Context, cfg providerConfig, stepLog io.Writer) (*acpGateway, error) {
	servers := e.mcpServers()
	if servers == nil {
		return nil, nil
	}
	if cfg.definition != nil && cfg.definition.IsRemote() {
		return nil, noFallbackError{errors.New("harness: a remote ACP agent cannot reach the MCP gateway")}
	}
	if id := runtimeWorkerID(ctx); id != "" && id != "local" {
		return nil, noFallbackError{fmt.Errorf("harness: %w: ACP agents on a worker are not supported yet with mcp_servers", errACPGateway)}
	}
	listener, closeGateway, err := e.openGateway(ctx, servers, nil, acpToolCLI, nil, stepLog)
	switch {
	case err == nil:
		return &acpGateway{listener: listener, close: closeGateway}, nil
	case errors.Is(err, errGatewayStopped):
		return nil, fmt.Errorf("harness: %w", context.Canceled)
	case errors.Is(err, agenttools.ErrNoMCPGateway), errors.Is(err, errGatewayListener), gatewayRefused(err):
		return nil, noFallbackError{fmt.Errorf("harness: %w: %w", errACPGateway, err)}
	}
	return nil, noFallbackError{fmt.Errorf("harness: %w", err)}
}

// verify closes the listener of an attempt whose turn ended, so that no later
// request counts, and fails it when the agent made no request with the
// secret of the attempt, as when it ignored the MCP server. The agent may
// have had effects, so there is no fallback attempt.
func (g *acpGateway) verify() error {
	_ = g.listener.Close()
	if g.listener.Reached() {
		return nil
	}
	return noFallbackError{fmt.Errorf("harness: %w: the ACP agent ended its turn without a request to the MCP gateway with the secret of the attempt", errACPGateway)}
}

// mcpServers returns the servers for session/new and session/load: the
// gateway when the attempt has one, which the agent must advertise HTTP MCP
// support for, and none otherwise, so a session that is loaded again loses
// its access when the step no longer names mcp_servers.
func (c *acpHarnessClient) mcpServers(init acp.InitializeResponse) ([]acp.McpServer, error) {
	if c.gateway == nil {
		return []acp.McpServer{}, nil
	}
	if !init.AgentCapabilities.McpCapabilities.Http {
		return nil, noFallbackError{fmt.Errorf("harness: %w: the ACP agent does not advertise HTTP MCP support (mcpCapabilities.http), which mcp_servers needs", errACPGateway)}
	}
	return []acp.McpServer{{Http: &acp.McpServerHttpInline{
		Name:    agentcli.GatewayServer,
		Url:     c.gateway.listener.URL(),
		Headers: []acp.HttpHeader{{Name: "Authorization", Value: "Bearer " + c.gateway.listener.Secret()}},
	}}}, nil
}

// sessionServerSource is the source that claude-agent-acp reports for an MCP
// server of session/new or session/load. A server of the agent's own
// configuration has another source, such as user or project.
const sessionServerSource = "dynamic"

// approveGatewayTool selects the allow_once option of a permission request
// for a tool of the MCP gateway of the attempt, whatever acp_permission says.
// The gateway enforces the tool restrictions and approvals itself. A request
// counts only when the structured metadata of the tool call attributes it to
// the gateway; the title and the tool name are display text and decide
// nothing.
func (c *acpHarnessClient) approveGatewayTool(params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, bool) {
	if c.gateway == nil || params.SessionId != c.session || !gatewayToolCall(params.ToolCall.Meta) {
		return acp.RequestPermissionResponse{}, false
	}
	return selectPermission(params.Options, acp.PermissionOptionKindAllowOnce)
}

// gatewayToolCall reports whether the metadata of a tool call attributes it
// to the gateway: _meta.claudeCode.mcpServer, as claude-agent-acp sends it,
// names the gateway server with the source of a server of the session
// request. The name alone decides nothing, since the agent's own
// configuration can give a server the same name.
func gatewayToolCall(meta map[string]any) bool {
	claude, _ := meta["claudeCode"].(map[string]any)
	server, _ := claude["mcpServer"].(map[string]any)
	name, _ := server["name"].(string)
	source, _ := server["source"].(string)
	return name == agentcli.GatewayServer && source == sessionServerSource
}

// maskedSecrets returns secrets with the secret of the gateway of the attempt.
func (c *acpHarnessClient) maskedSecrets(secrets []string) []string {
	if c.gateway == nil {
		return secrets
	}
	return append(secrets[:len(secrets):len(secrets)], c.gateway.listener.Secret())
}
