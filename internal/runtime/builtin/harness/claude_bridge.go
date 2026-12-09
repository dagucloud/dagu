// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// Spec 091, "Tool bridge": what an attempt of the provider claude builds
// around its CLI for the DAG tools of the step.

// reasonBridgeUnavailable is the reason of an attempt whose CLI cannot reach
// the tool bridge, or whose bridge cannot start.
const reasonBridgeUnavailable = "bridge_unavailable"

// maxCLIToolNameLen is the longest name that the CLI accepts for a tool. The
// CLI names a tool of the bridge mcp__dagu__<name>.
const maxCLIToolNameLen = 64

// bridgeToolPrefix starts the name that the CLI gives a tool of the bridge.
const bridgeToolPrefix = "mcp__" + agenttools.BridgeServerName + "__"

// bridgeCatalog builds the effective catalog of the DAG tools of the step. It
// returns nil when the step has no DAG tool. An error fails the step before
// its CLI starts.
func (a *agentHarness) bridgeCatalog(ctx context.Context) (*agenttools.ToolRegistry, error) {
	cli := a.step.AgentRun.CLI
	if cli == nil || len(cli.Tools) == 0 {
		return nil, nil
	}
	registry, err := agenttools.BuildAgentToolRegistry(ctx, cli.Tools)
	if err != nil {
		return nil, fmt.Errorf("agent.run: %w", err)
	}
	for _, tool := range registry.ToLLMTools() {
		// Dagu does not cut the name: the author uses a DAG with a shorter name.
		if name := tool.Function.Name; len(bridgeToolPrefix+name) > maxCLIToolNameLen {
			return nil, fmt.Errorf("agent.run: the tool %q is too long for the tool bridge: the CLI takes at most %d characters for %s<name>",
				name, maxCLIToolNameLen, bridgeToolPrefix)
		}
	}
	return registry, nil
}

// toolDefinitions returns the record of the effective catalog of registry,
// with secrets masked in the descriptions. It returns nil when registry is
// nil.
func toolDefinitions(registry *agenttools.ToolRegistry, secrets []string) []ir.ToolDefinition {
	if registry == nil {
		return nil
	}
	tools := registry.ToolDefinitions()
	masker := masking.NewValueMasker(secrets)
	for i := range tools {
		tools[i].Description = masker.MaskString(tools[i].Description)
	}
	return tools
}

// startBridge starts the tool bridge of the attempt for registry, whose secret
// the step's logs mask. A call refuses arguments that hold one of secrets. It
// returns nil when registry is nil.
func (a *agentHarness) startBridge(ctx context.Context, registry *agenttools.ToolRegistry, secrets []string) (*agenttools.Bridge, error) {
	if registry == nil {
		return nil, nil
	}
	bridge, err := agenttools.StartBridge(ctx, agenttools.BridgeOptions{
		Registry:       registry,
		ResultMaxBytes: agenttools.ToolResultMaxBytes(ctx, nil),
		MaxToolCalls:   a.step.AgentRun.MaxToolCalls,
		Secrets:        secrets,
		DAGRunID:       runtime.GetDAGContext(ctx).DAGRunID,
		Step:           a.step.Name,
	})
	if err != nil {
		return nil, executor.NewAgentError(executor.AgentKindError, 1, reasonBridgeUnavailable, err)
	}
	if a.maskSecrets != nil {
		a.maskSecrets(bridge.Secret())
	}
	return bridge, nil
}

// claudeMCPServer is a server of the MCP config of an attempt.
type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

// claudeMCPConfig returns the MCP config of an attempt: the server of bridge,
// or no server when bridge is nil. The header carries the secret of the
// attempt, so the config goes to its file and nowhere else.
func claudeMCPConfig(bridge *agenttools.Bridge) ([]byte, error) {
	servers := map[string]claudeMCPServer{}
	if bridge != nil {
		servers[agenttools.BridgeServerName] = claudeMCPServer{
			Type:    "http",
			URL:     bridge.URL(),
			Headers: map[string]string{"Authorization": "Bearer " + bridge.Secret()},
		}
	}
	return json.Marshal(map[string]any{"mcpServers": servers})
}

// bridgeAllowRules returns the allow rule of each tool of bridge, or nil when
// bridge is nil.
func bridgeAllowRules(bridge *agenttools.Bridge) []string {
	if bridge == nil {
		return nil
	}
	names := bridge.ToolNames()
	rules := make([]string, 0, len(names))
	for _, name := range names {
		rules = append(rules, bridgeToolPrefix+name)
	}
	return rules
}
