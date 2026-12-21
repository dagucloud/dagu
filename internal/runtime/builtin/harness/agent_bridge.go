// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// Spec 091, "Tool bridge": what an attempt of an agent.run step builds
// around its CLI for the DAG tools of the step.

// reasonBridgeUnavailable is the reason of an attempt whose CLI cannot reach
// the tool bridge, or whose bridge cannot start.
const reasonBridgeUnavailable = "bridge_unavailable"

// bridgeCatalog builds the effective catalog of the DAG tools of the step,
// with the tools of its skills for a provider that reads them through tools,
// and ask_user for a step with ask_user. It returns nil when the step has no
// such tool. An error fails the step
// before its CLI starts, also when a tool, DAG or skill name, or the
// description or input schema of a tool, holds one of secrets: the record and
// the tools of the CLI hold them.
func (a *agentHarness) bridgeCatalog(ctx context.Context, secrets []string) (*agenttools.ToolRegistry, error) {
	cli := a.step.AgentRun.CLI
	// Only a driven CLI reaches a tool bridge.
	if a.driver == nil || cli == nil && a.questions == nil {
		return nil, nil
	}
	if cli == nil {
		cli = &ir.AgentCLIConfig{}
	}
	var skills []ir.SkillEntry
	if _, ok := a.driver.Skills.(agentcli.SkillTools); ok {
		skills = cli.Skills
	}
	if len(cli.Tools) == 0 && len(skills) == 0 && a.questions == nil {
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
	if a.questions != nil {
		if registry, err = registry.WithAskUser(ctx, nil, a.questions); err != nil {
			return nil, fmt.Errorf("agent.run: %w", err)
		}
	}
	form := toolForm(a.cli, agentcli.BridgeServer)
	tools := registry.ToLLMTools()
	if err := checkServedTools(tools, secrets); err != nil {
		return nil, err
	}
	for _, tool := range tools {
		name := tool.Function.Name
		// Dagu does not cut the name: the author uses a DAG with a shorter name.
		if len(form.Prefix+name) > form.Max {
			return nil, fmt.Errorf("agent.run: the tool %q is too long for the tool bridge: the CLI takes at most %d characters for %s<name>",
				name, form.Max, form.Prefix)
		}
		if input := form.AddedInput(tool.Function.Parameters); input != "" {
			return nil, fmt.Errorf("agent.run: the tool %q declares the input %q, which the CLI adds to each tool for its own use", name, input)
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

// startBridge starts the tool bridge of the attempt for registry, as
// openBridge does. It returns nil when registry is nil.
func (a *agentHarness) startBridge(ctx context.Context, registry *agenttools.ToolRegistry, calls *agenttools.CallLog, secrets []string) (*agenttools.Bridge, error) {
	if registry == nil {
		return nil, nil
	}
	bridge, err := a.openBridge(ctx, registry, calls, secrets, a.cli, a.step.AgentRun.MaxToolCalls)
	if err != nil {
		return nil, executor.NewAgentError(ir.AgentKindError, 1, reasonBridgeUnavailable, err)
	}
	return bridge, nil
}

// openBridge starts the tool bridge of an attempt of cli for registry, whose
// secret the step's logs mask, with maxCalls as the limit of its calls, 0
// for the default. A call refuses arguments that hold one of secrets, and
// calls, when not nil, records each call that the bridge admits.
func (e *harnessExecutor) openBridge(ctx context.Context, registry *agenttools.ToolRegistry, calls *agenttools.CallLog, secrets []string, cli *agentcli.CLI, maxCalls int) (*agenttools.Bridge, error) {
	bridge, err := agenttools.StartBridge(ctx, agenttools.BridgeOptions{
		Registry:       registry,
		ResultMaxBytes: agenttools.ToolResultMaxBytes(ctx, nil),
		MaxToolCalls:   maxCalls,
		Secrets:        secrets,
		DAGRunID:       runtime.GetDAGContext(ctx).DAGRunID,
		Step:           e.step.Name,
		Calls:          calls,
		CLIInputs:      cli.MCP.AddedInputs,
	})
	if err != nil {
		return nil, err
	}
	if e.maskSecrets != nil {
		e.maskSecrets(bridge.Secret())
	}
	return bridge, nil
}
