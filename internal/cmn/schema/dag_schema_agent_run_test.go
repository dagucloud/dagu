// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The schema of agent.run accepts what the checks of the loader accept, and
// refuses what they refuse: the keys of a later version, a key that the
// provider cannot run, and the rules of Spec 093 that need no catalog.
func TestDAGSchemaAgentRun(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	step := func(extra, with string) string {
		return "steps:\n  - id: review\n    action: agent.run\n" + extra + "    with: { prompt: Review the patch., " + with + " }\n"
	}
	for _, doc := range []string{
		step("", "provider: claude, system: Be brief., connection: cle1, model: sonnet, effort: max, max_tool_iterations: 20, max_tool_calls: 5"),
		step("    timeout_sec: 60\n", "provider: codex, connection: openai-team, model: '${MODEL}', effort: high"),
		step("", "provider: pi, effort: xhigh"),
		step("", "provider: copilot, model: m"),
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
	for _, doc := range []string{
		"steps:\n  - action: agent.run\n    with: { provider: claude }\n",
		"steps:\n  - action: agent.run\n    with: { prompt: hi }\n",
		step("", "provider: '${PROVIDER}'"),
		step("", "provider: claude, bogus: 1"),
		step("", "provider: claude, dags: [{ name: lookup }]"),
		step("", "provider: claude, tools: { builtin: { read: true } }"),
		step("", "provider: claude, skills: [tone]"),
		step("", "provider: claude, mcp_servers: [{ connection: tracker }]"),
		step("", "provider: claude, connection: '${CONN}', model: m"),
		step("", "provider: claude, connection: cle1"),
		step("", "provider: claude, effort: extreme"),
		step("", "provider: codex, system: Be brief."),
		step("", "provider: codex, max_tool_calls: 5"),
		step("", "provider: copilot, connection: cle1, model: m"),
		step("", "provider: pi, effort: max"),
		step("    output_schema: { type: object }\n", "provider: claude"),
		step("    container: { image: alpine }\n", "provider: claude"),
		step("    secrets: [TOKEN]\n", "provider: claude"),
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
}
