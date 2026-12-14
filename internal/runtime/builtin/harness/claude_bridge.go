// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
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

// bridgeCatalog builds the effective catalog of the DAG tools of the step,
// with the tools of its skills for a provider that reads them through tools.
// It returns nil when the step has no such tool. An error fails the step
// before its CLI starts, also when a tool, DAG or skill name, or the
// description or input schema of a tool, holds one of secrets: the record and
// the tools of the CLI hold them.
func (a *agentHarness) bridgeCatalog(ctx context.Context, secrets []string) (*agenttools.ToolRegistry, error) {
	cli := a.step.AgentRun.CLI
	if cli == nil {
		return nil, nil
	}
	var skills []ir.SkillEntry
	if ir.HasAgentSkillTools(a.step.AgentRun.Provider) {
		skills = cli.Skills
	}
	if len(cli.Tools) == 0 && len(skills) == 0 {
		return nil, nil
	}
	for i, entry := range skills {
		if holdsSecret(entry.Name, secrets) {
			return nil, fmt.Errorf("agent.run: the name of with.skills[%d] holds the value of a secret of the run, which Dagu never records or passes to the CLI", i)
		}
	}
	registry, err := a.buildCatalog(ctx, cli.Tools, skills, secrets)
	if err != nil {
		if _, ok := executor.AsAgentError(err); ok {
			return nil, err
		}
		return nil, fmt.Errorf("agent.run: %w", err)
	}
	for i, entry := range cli.Tools {
		names := []string{entry.Name, entry.DAG, entry.ToolName()}
		if dag, ok := registry.GetDAGByToolName(entry.ToolName()); ok {
			names = append(names, dag.Name)
		}
		if slices.ContainsFunc(names, func(name string) bool { return holdsSecret(name, secrets) }) {
			return nil, fmt.Errorf("agent.run: a tool or DAG name of with.dags[%d] holds the value of a secret of the run, which Dagu never records or passes to the CLI", i)
		}
	}
	prefix, limit := a.dialect.bridgeToolPrefix, a.dialect.maxToolNameLen
	tools := registry.ToLLMTools()
	if err := checkServedTools(tools, secrets); err != nil {
		return nil, err
	}
	for _, tool := range tools {
		// Dagu does not cut the name: the author uses a DAG with a shorter name.
		if name := tool.Function.Name; len(prefix+name) > limit {
			return nil, fmt.Errorf("agent.run: the tool %q is too long for the tool bridge: the CLI takes at most %d characters for %s<name>",
				name, limit, prefix)
		}
	}
	return registry, nil
}

// checkServedTools fails when the description or the input schema of one of
// tools, which the bridge serves to the CLI, holds one of secrets.
func checkServedTools(tools []llm.Tool, secrets []string) error {
	for _, tool := range tools {
		schema, err := json.Marshal(tool.Function.Parameters)
		if err != nil {
			return fmt.Errorf("agent.run: the input schema of the tool %q: %w", tool.Function.Name, err)
		}
		if holdsSecret(tool.Function.Description, secrets) || holdsSecret(string(schema), secrets) {
			return fmt.Errorf("agent.run: the description or input schema of the tool %q holds the value of a secret of the run, which Dagu never passes to the CLI",
				tool.Function.Name)
		}
	}
	return nil
}

// buildCatalog builds the catalog of the tools and the skills of the step.
// A catalog with skills reads them as a mount does: a stop of the step ends
// the read, and a skill that the step cannot read is a skillsFailure.
func (a *agentHarness) buildCatalog(ctx context.Context, tools []ir.ToolEntry, skills []ir.SkillEntry, secrets []string) (*agenttools.ToolRegistry, error) {
	if len(skills) == 0 {
		return agenttools.BuildAgentToolRegistry(ctx, tools, skills)
	}
	var registry *agenttools.ToolRegistry
	stopped, err := a.whileSkillsLoad(ctx, func(ctx context.Context) error {
		var err error
		registry, err = agenttools.BuildAgentToolRegistry(ctx, tools, skills)
		return err
	})
	if _, ok := errors.AsType[*agenttools.SkillsError](err); ok || (err != nil && stopped) {
		return nil, skillsFailure(stopped, err, masking.NewValueMasker(secrets))
	}
	return registry, err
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

// claudeMCPConfig returns the MCP config of an attempt: the server of bridge
// and the server of gateway, each when it is not nil. A header carries a
// secret of the attempt, so the config goes to its file and nowhere else.
// The servers are in the order of their names.
func claudeMCPConfig(bridge *agenttools.Bridge, gateway *agenttools.MCPListener) ([]byte, error) {
	servers := map[string]claudeMCPServer{}
	if bridge != nil {
		servers[agenttools.BridgeServerName] = claudeMCPServer{
			Type:    "http",
			URL:     bridge.URL(),
			Headers: map[string]string{"Authorization": "Bearer " + bridge.Secret()},
		}
	}
	if gateway != nil {
		servers[agenttools.MCPGatewayServerName] = claudeMCPServer{
			Type:    "http",
			URL:     gateway.URL(),
			Headers: map[string]string{"Authorization": "Bearer " + gateway.Secret()},
		}
	}
	return json.Marshal(map[string]any{"mcpServers": servers})
}

// writeMCPConfig writes the MCP config of an attempt, with the servers of
// bridge and gateway that are not nil, in a new folder of step that the CLI
// can read and cannot change, and not in the config directory of the
// attempt. It returns the path of the file with the func that removes the
// folder.
func writeMCPConfig(step *sandbox.Step, _ string, bridge *agenttools.Bridge, gateway *agenttools.MCPListener) (string, func() error, error) {
	config, err := claudeMCPConfig(bridge, gateway)
	if err != nil {
		return "", nil, err
	}
	return writeReadOnlyFile(step, "dagu-claude-mcp-", "mcp.json", config)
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

// claudeBridgeMissed is the bridgeMissed of claude, which tells in its event
// system/init whether it connected to the bridge.
func claudeBridgeMissed(transcript agentTranscript, _ *agenttools.Bridge) string {
	if transcript.bridgeUnreached {
		return "the CLI did not report the tool bridge as connected"
	}
	return ""
}

// claudeToolCalls is the toolCalls of claude, whose stream lists each call.
func claudeToolCalls(transcript agentTranscript, _ *agenttools.Bridge) []string {
	return transcript.toolCalls
}

const (
	// maxInitWatchBytes bounds the part of the stream that serversUnreached
	// reads for the event system/init, which the CLI writes first.
	maxInitWatchBytes = 1 << 20
	// initWatchInterval is the wait of serversUnreached for more output.
	initWatchInterval = 50 * time.Millisecond
)

// serversUnreached follows the file at path, the stdout of the running CLI,
// from its start, and reports whether the first event system/init does not
// give each of servers the status connected. It returns false once exited is
// closed, or after maxInitWatchBytes with no such event, and keeps nothing
// but the line that it reads. It reads through a handle of its own, so it
// never moves the file position that the CLI writes at.
func serversUnreached(path string, exited <-chan struct{}, servers []string) bool {
	spool, err := os.Open(path) //nolint:gosec // path is the stdout spool that the attempt created.
	if err != nil {
		return false
	}
	defer func() { _ = spool.Close() }()
	tick := time.NewTicker(initWatchInterval)
	defer tick.Stop()
	buf := make([]byte, 32<<10)
	var line []byte
	var offset int64
	for offset < maxInitWatchBytes {
		n, err := spool.ReadAt(buf[:min(int64(len(buf)), maxInitWatchBytes-offset)], offset)
		offset += int64(n)
		for chunk := buf[:n]; len(chunk) > 0; {
			end := bytes.IndexByte(chunk, '\n')
			if end < 0 {
				line = append(line, chunk...)
				break
			}
			line = append(line, chunk[:end]...)
			chunk = chunk[end+1:]
			if event, ok := parseEvent(line); ok && event.isInit() {
				return slices.ContainsFunc(servers, func(name string) bool { return !event.connected(name) })
			}
			line = line[:0]
		}
		if n > 0 && err == nil {
			continue
		}
		select {
		case <-exited:
			return false
		case <-tick.C:
		}
	}
	return false
}
