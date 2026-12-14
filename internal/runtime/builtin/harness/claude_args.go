// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// claudeInvocation is what the command of one attempt of an agent.run step
// with the provider claude needs. A key of the step never becomes a free
// flag of the CLI.
type claudeInvocation struct {
	prompt string
	model  string
	// effort is empty when the step has no key effort.
	effort string
	// system passes as written. It is empty when the step has no key
	// system, or one that adds no text.
	system string
	// tools holds the tool keys of the step. It is nil when the step has
	// none.
	tools *ir.AgentCLIConfig
	// bridgeRules are the allow rules of the tools of the tool bridge, and
	// gatewayRules those of the MCP gateway. Each is nil when the attempt
	// has no such server.
	bridgeRules  []string
	gatewayRules []string
	// mcpConfig is the path of the MCP config of the attempt.
	mcpConfig string
	// agentDir is the agent directory of the mounted skills. It is empty
	// when the step has no skill.
	agentDir string
	// maxTurns is nil when the step has no key max_tool_iterations.
	maxTurns *int
	// jsonSchema is the output_schema of the step as one line of JSON. It
	// is empty when the step has none.
	jsonSchema string
}

// claudeLaunch returns the arguments of an attempt of claude for in. claude
// needs no variable beyond those of its adapter and no stdin, and runs in
// the working directory of the step.
func claudeLaunch(in agentInvocation) agentCommand {
	return agentCommand{args: claudeInvocation{
		prompt: in.prompt, model: in.model, effort: in.effort, system: in.system,
		tools: in.tools, bridgeRules: bridgeAllowRules(in.bridge), gatewayRules: gatewayAllowRules(in.gateway),
		mcpConfig: in.bridgeConfig, agentDir: in.agentDir, maxTurns: in.maxTurns, jsonSchema: in.jsonSchema,
	}.args()}
}

// args returns the arguments in the order of Spec 091, "Flags of the claude
// provider". A flag is absent when its key is absent. The CLI gets only the
// built-in tools of the step, and loads only the settings of the empty config
// directory of its attempt (Spec 093, "CLIs").
func (c claudeInvocation) args() []string {
	args := []string{
		"-p", c.prompt,
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
	}
	if c.model != "" {
		args = append(args, "--model", c.model)
	}
	if c.effort != "" {
		args = append(args, "--effort", c.effort)
	}
	if c.system != "" {
		args = append(args, "--append-system-prompt", c.system)
	}
	args = append(args, c.toolArgs()...)
	args = append(args, "--strict-mcp-config", "--mcp-config", c.mcpConfig)
	if c.agentDir != "" {
		args = append(args, "--add-dir", c.agentDir)
	}
	if c.maxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*c.maxTurns))
	}
	if c.jsonSchema != "" {
		args = append(args, "--json-schema", c.jsonSchema)
	}
	return append(args, "--"+claudeSettingSourcesFlag, "user")
}

// toolArgs returns --tools with the built-in tools of the step, then the
// allow rules of those tools, of the tool bridge and of the MCP gateway, and
// the deny rules
// (Spec 091, "Flags of the claude provider"). Each rule is one argument. The
// shell tool is allowed only through its patterns.
func (c claudeInvocation) toolArgs() []string {
	var names, allow, deny []string
	if c.tools != nil && c.tools.Builtin != nil {
		b := c.tools.Builtin
		for _, tool := range []struct {
			on    bool
			names []string
		}{
			{b.Read, []string{"Read"}},
			{b.Write, []string{"Write"}},
			{b.Edit, []string{"Edit"}},
			{b.Search, []string{"Grep", "Glob"}},
		} {
			if tool.on {
				names = append(names, tool.names...)
			}
		}
		allow = slices.Clone(names)
		if b.Shell != nil {
			names = append(names, "Bash")
			for _, pattern := range b.Shell.Allow {
				allow = append(allow, "Bash("+pattern+")")
			}
			for _, pattern := range b.Shell.Deny {
				deny = append(deny, "Bash("+pattern+")")
			}
		}
	}
	// The tool Skill reads the mounted skills, which --tools would remove.
	if c.agentDir != "" {
		names = append(names, claudeSkillTool)
		allow = append(allow, claudeSkillTool)
	}
	allow = append(append(allow, c.bridgeRules...), c.gatewayRules...)
	args := []string{"--tools", strings.Join(names, ",")}
	if len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}
