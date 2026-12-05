// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The schema of agent.run accepts what the checks of the loader accept, and
// refuses what they refuse: the keys of a later version, a key that the
// provider cannot run, and the rules of Spec 093 that need neither a catalog
// nor the harnesses entries.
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
		step("", "provider: claude, dags: [{ name: lookup, params: { A: b, Q: { from_ai: true } } }], tools: { builtin: { read: true, search: true, shell: { allow: ['git diff *'], deny: ['git push *'] } } }, skills: [tone]"),
		// A harnesses entry, of the DAG or of the base config, can take the
		// name of a built-in CLI, so the loader alone checks the rules of
		// Spec 093 that depend on the CLI.
		step("", "provider: copilot, connection: cle1, model: m"),
		step("", "provider: pi, effort: max"),
		step("    untrusted: true\n", "provider: claude"),
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
	for _, doc := range []string{
		"steps:\n  - action: agent.run\n    with: { provider: claude }\n",
		"steps:\n  - action: agent.run\n    with: { prompt: hi }\n",
		step("", "provider: '${PROVIDER}'"),
		step("", "provider: claude, bogus: 1"),
		step("", "provider: codex, dags: [{ name: lookup }]"),
		step("", "provider: codex, tools: { builtin: { read: true } }"),
		step("", "provider: codex, skills: [tone]"),
		step("", "provider: claude, mcp_servers: [{ connection: tracker }]"),
		step("", "provider: claude, connection: '${CONN}', model: m"),
		step("", "provider: claude, connection: cle1"),
		step("", "provider: claude, effort: extreme"),
		step("", "provider: codex, system: Be brief."),
		step("", "provider: codex, max_tool_calls: 5"),
		step("    output_schema: { type: object }\n", "provider: claude"),
		step("    container: { image: alpine }\n", "provider: claude"),
		step("    secrets: [TOKEN]\n", "provider: claude"),
		step("    untrusted: false\n", "provider: claude"),
		"steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - action: agent.run\n          with: { provider: claude, prompt: hi }\n",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
}

// The tool map of agent.run is closed: it has the category builtin only, with
// the keys and the values of Spec 090. The list form of tools is not valid.
func TestDAGSchemaAgentRunTools(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	const head = "steps:\n  - action: agent.run\n    with:\n      provider: claude\n      prompt: hi\n      "
	for name, with := range map[string]string{
		"tool entry if":     "dags: [{ name: a, if: ['true'] }]",
		"dags in tools":     "tools: { dags: [{ name: a }] }",
		"dags not a list":   "dags: { name: a }",
		"mcp category":      "tools: { mcp: [{ name: docs, url: 'http://x' }] }",
		"unknown category":  "tools: { toolsets: [{ name: a }] }",
		"shell true":        "tools: { builtin: { shell: true } }",
		"shell star":        "tools: { builtin: { shell: { allow: ['*'] } } }",
		"shell spaced star": "tools: { builtin: { shell: { allow: ['ls', ' * '] } } }",
		"shell blank deny":  "tools: { builtin: { shell: { allow: ['ls'], deny: ['  '] } } }",
		"shell no allow":    "tools: { builtin: { shell: { deny: ['rm *'] } } }",
		"builtin key":       "tools: { builtin: { delete: true } }",
		"builtin false":     "tools: { builtin: { read: false } }",
		"builtin empty":     "tools: { builtin: {} }",
		"tools list":        "tools: [lookup]",
		"skill object":      "skills: [{ name: tone }]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Error(t, resolved.Validate(mustParseYAMLDocument(t, head+with+"\n")))
		})
	}
}
