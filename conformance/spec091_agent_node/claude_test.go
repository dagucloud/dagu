// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// The command of claude has the flags of Spec 091 in their order, with no
// --bare, and the MCP config of an attempt with no DAG tool has no server,
// only its owner reads it, and it ends with the attempt. A step with
// output_schema writes the typed result to stdout as one line of JSON, and
// publishes its properties and tool_calls. The saved step is the agent.run
// step with its template, compiled to harness.run (Spec 091 §Flags of the
// claude provider, §Typed result, §The action).
func TestClaudeFlags(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.start("flags.yaml").ExpectExitCode(0)

	argv := p.argv(1)
	mcpConfig := flagValue(t, argv, "--mcp-config")
	require.Equal(t, []string{
		"-p", "typed p-42",
		"--output-format", "stream-json", "--verbose",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--model", "claude-sonnet-4-6",
		"--effort", "high",
		"--append-system-prompt", "Be brief.",
		"--tools", "Read,Grep,Glob,Bash",
		"--allowedTools", "Read", "Grep", "Glob", "Bash(git diff *)",
		"--disallowedTools", "Bash(git push *)",
		"--strict-mcp-config", "--mcp-config", mcpConfig,
		"--max-turns", "7",
		"--json-schema", `{"additionalProperties":false,"properties":{"verdict":{"enum":["accept","reject"],"type":"string"}},"required":["verdict"],"type":"object"}`,
		"--setting-sources", "user",
	}, argv)
	require.JSONEq(t, `{"mcpServers":{}}`, p.file("mcp.1.json"))
	if runtime.GOOS != "windows" {
		require.Equal(t, "-r--------", p.file("mcp.1.mode"))
	}
	require.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")

	p.dagu.ExpectTextFileContent("review.out", `{"verdict":"accept"}`+"\n")
	p.dagu.ExpectTextFileContent("check.out", `accept ["search"]`+"\n")

	step := p.node("flags", "review").Step
	require.NotNil(t, step.AgentRun)
	require.Equal(t, "claude", step.AgentRun.Provider)
	require.Equal(t, "anthropic-main", step.AgentRun.Connection)
	require.Equal(t, "claude-sonnet-4-6", step.AgentRun.Model)
	require.Equal(t, "typed ${PATCH_ID}", step.AgentRun.Prompt, "the saved step keeps the template")
	require.Equal(t, "harness", step.ExecutorConfig.Type)
}

// A step with skills mounts the whole folder of each skill, with the
// original bytes of SKILL.md, in the agent directory that claude gets with
// --add-dir beside the tool Skill. The directory ends with the attempt, and
// the record of the step lists each skill with its hash (Spec 091 §Skills).
func TestClaudeSkills(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.start("skills.yaml").ExpectExitCode(0)

	p.dagu.ExpectTextFileContent("mounted.txt",
		"review-guide/SKILL.md\nreview-guide/assets/logo.txt\nreview-guide/references/checklist.md\n")
	original, err := fileutil.ReadFile(p.dagu.ProjectPath("skills/review-guide/SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, string(original), p.file("mounted-review-guide.md"))

	argv := p.argv(1)
	require.Equal(t, "Skill", flagValue(t, argv, "--tools"))
	require.Equal(t, "Skill", flagValue(t, argv, "--allowedTools"))
	require.NoDirExists(t, flagValue(t, argv, "--add-dir"), "the agent directory ends with the attempt")

	skills := p.node("skills", "review").SkillDefinitions
	require.Len(t, skills, 1)
	require.Equal(t, "review-guide", skills[0].Name)
	require.Equal(t, "How to review a change. Use when asked for a review.", skills[0].Description)
	require.NotEmpty(t, skills[0].Hash)
}
