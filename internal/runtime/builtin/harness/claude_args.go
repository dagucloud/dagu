// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import "strconv"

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
	// mcpConfig is the path of the MCP config of the attempt.
	mcpConfig string
	// maxTurns is nil when the step has no key max_tool_iterations.
	maxTurns *int
}

// args returns the arguments in the order of Spec 091, "Flags of the claude
// provider". A flag is absent when its key is absent. The CLI gets no
// built-in tool, and loads only the settings of the empty config directory
// of its attempt (Spec 093, "CLIs").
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
	args = append(args, "--tools", "", "--strict-mcp-config", "--mcp-config", c.mcpConfig)
	if c.maxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*c.maxTurns))
	}
	return append(args, "--"+claudeSettingSourcesFlag, "user")
}
