// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step accepts the category builtin and mcp entries, and keeps them in
// the compiled form, with the shell patterns as the author wrote them. The
// value of an mcp entry stays a template until the step runs.
func TestAgentRunKeepsTheBuiltinToolsAndMCP(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: ask
    action: agent.run
    with:
      provider: claude
      connection: test-endpoint
      model: claude-test
      prompt: hello
      max_tool_calls: 5
      tools:
        builtin:
          read: true
          shell: { allow: ['git diff *'], deny: ['git push *'] }
        mcp:
          - name: docs
            url: ${DOCS_URL}
            headers: { Authorization: "Bearer ${DOCS_TOKEN}" }
            allow: [search]
`)
	require.NoError(t, err)
	run := dag.Steps[0].AgentRun
	assert.Equal(t, 5, run.MaxToolCalls)
	cli := run.CLI
	require.NotNil(t, cli)
	require.Len(t, cli.Tools, 2)
	assert.Equal(t, ir.ToolEntryMCP, cli.Tools[0].Kind, "the entries of the lists come before the builtin entry")
	assert.Equal(t, "docs", cli.Tools[0].Name)
	assert.Equal(t, "${DOCS_URL}", cli.Tools[0].MCP.URL)
	builtin := cli.Tools[1].Builtin
	require.NotNil(t, builtin)
	assert.True(t, builtin.Read)
	assert.Equal(t, []string{"git diff *"}, builtin.Shell.Allow)
	assert.Equal(t, []string{"git push *"}, builtin.Shell.Deny)
}

// An mcp entry with no url names a MCP server entry of the AI page. The step keeps
// it with the key allow and no URL, and the DAG needs the capability of the relay.
func TestAgentRunKeepsANamedMCPEntry(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: ask
    action: agent.run
    with:
      provider: claude
      connection: test-endpoint
      model: claude-test
      prompt: hello
      tools:
        mcp:
          - { name: docs, allow: [search] }
          - { name: other, url: "http://127.0.0.1:1", allow: [x] }
`)
	require.NoError(t, err)
	step := dag.Steps[0]
	assert.Equal(t, []string{"docs"}, step.AIMCPServers())
	assert.Equal(t, []string{"search"}, step.MCPAllow("docs"))
	assert.Equal(t, []string{ir.CapabilityAIRelay}, dag.RequiredCapabilities())

	for name, tools := range map[string]string{
		"headers":  "          - { name: docs, headers: { Authorization: x }, allow: [search] }",
		"no allow": "          - { name: docs }",
	} {
		_, err := loadAgentRun(t, t.TempDir(), "steps:\n  - id: ask\n    action: agent.run\n    with:\n      provider: claude\n      connection: test-endpoint\n      model: claude-test\n      prompt: hello\n      tools:\n        mcp:\n"+tools+"\n")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "with.tools.mcp[0]", name)
	}
}

// A step keeps the Dagu tools for the tool bridge: the entries of dags, in the
// order written, next to the mcp entries and the builtin entry.
func TestAgentRunKeepsTheDaguTools(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: ask
    action: agent.run
    with:
      provider: claude
      connection: test-endpoint
      model: claude-test
      prompt: hello
      tools:
        builtin: { read: true }
        mcp:
          - { name: docs, url: "http://127.0.0.1:1", allow: [search] }
      dags:
        - name: lookup
        - name: refund
          params:
            CUSTOMER_ID: c-42
            AMOUNT: { from_ai: true }
`)
	require.NoError(t, err)
	cli := dag.Steps[0].AgentRun.CLI
	require.NotNil(t, cli)

	kinds := make([]ir.ToolEntryKind, 0, len(cli.Tools))
	for _, entry := range cli.Tools {
		kinds = append(kinds, entry.Kind)
	}
	assert.Equal(t, []ir.ToolEntryKind{
		ir.ToolEntryDAG, ir.ToolEntryDAG, ir.ToolEntryMCP, ir.ToolEntryBuiltin,
	}, kinds)
	assert.Equal(t, "lookup", cli.Tools[0].DAG)
	assert.Equal(t, "refund", cli.Tools[1].DAG)
	assert.Equal(t, "c-42", cli.Tools[1].Params["CUSTOMER_ID"].Value)
	assert.True(t, cli.Tools[1].Params["AMOUNT"].FromAI)
}
