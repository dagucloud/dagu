// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The schema of agent.run accepts what the checks of the loader accept, and
// refuses what they refuse without the harnesses of the DAG: a provider that
// is blank or a reference, the keys of a later version, a key that neither a
// built-in CLI nor an entry of harnesses takes, a built-in tool that a
// built-in CLI lacks, built-in tools that it does not turn on together, the
// rules of Spec 093 that need no catalog, and an output_schema that is not
// closed. Any other name of a provider can be an entry of harnesses.
func TestDAGSchemaAgentRun(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	step := func(extra, with string) string {
		return "steps:\n  - id: review\n    action: agent.run\n" + extra + "    with: { prompt: Review the patch., " + with + " }\n"
	}
	for _, doc := range []string{
		step("", "provider: claude, system: Be brief., connection: cle1, model: sonnet, effort: max, max_tool_iterations: 20, max_tool_calls: 5"),
		step("    timeout_sec: 60\n", "provider: codex, connection: openai-team, model: '${MODEL}', effort: high"),
		step("", "provider: codex, system: Be brief."),
		step("", "provider: codex, dags: [{ name: lookup, params: { A: b } }], tools: {}, max_tool_calls: 5"),
		step("", "provider: codex, skills: [tone]"),
		step("", "provider: codex, max_tool_iterations: 3"),
		step("", "provider: codex, mcp_servers: [{ connection: tracker }]"),
		step("", "provider: pi"),
		step("", "provider: my-cli"),
		step("", "provider: claude, mcp_servers: [docs, { connection: tracker, tools: [search], unattended: [search] }]"),
		step("    output_schema: { type: object, additionalProperties: false, properties: {} }\n", "provider: codex"),
		// Every provider gets output_schema, through a typed reply when it
		// has no schema input.
		step("    output_schema: { type: object, additionalProperties: false, properties: {} }\n", "provider: gemini"),
		step("    output_schema: { type: object, additionalProperties: false, properties: {} }\n", "provider: cursor"),
		step("", "provider: codex, stdin: the diff, args: [--verbose], fallback: [{ provider: claude, connection: cle1, model: m, effort: high, args: [-v] }]"),
		step("", "provider: codex, tools: { builtin: { write: true, edit: true } }"),
		// The loader trims the provider with strings.TrimSpace.
		step("", "provider: ' claude '"),
		step("", "provider: \"\\u0085claude\\u3000\""),
		step("", "provider: claude, dags: [{ name: lookup, params: { A: b, Q: { from_ai: true } } }], tools: { builtin: { read: true, search: true, shell: { allow: ['git diff *'], deny: ['git push *'] } } }, skills: [tone]"),
		step("    output_schema: { type: object, additionalProperties: false, properties: {} }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, required: [a], properties: { a: { type: array, items: { $ref: '#/$defs/item' } } }, "+
			"$defs: { item: { type: object, additionalProperties: false, properties: { b: { type: string } } } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { email: { type: string }, phone: { type: string } }, "+
			"anyOf: [{ required: [email] }, { required: [phone] }] }\n", "provider: claude"),
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
	for _, doc := range []string{
		"steps:\n  - action: agent.run\n    with: { provider: claude }\n",
		"steps:\n  - action: agent.run\n    with: { prompt: hi }\n",
		step("", "provider: '${PROVIDER}'"),
		step("", "provider: ' '"),
		step("", "provider: claude, bogus: 1"),
		// A text agent has no system channel, and cursor, which takes no
		// API key, has no model adapter.
		step("", "provider: amp, system: Be brief."),
		step("", "provider: ' cursor ', connection: cle1, model: m"),
		step("", "provider: codex, tools: { builtin: { read: true } }"),
		step("", "provider: ' codex ', tools: { builtin: { read: true } }"),
		step("", "provider: \"\\u0085codex\", tools: { builtin: { read: true } }"),
		step("", "provider: codex, fallback: [{ provider: claude, system: Be brief. }]"),
		// codex turns on write and edit only together, and neither with shell.
		step("", "provider: codex, tools: { builtin: { write: true } }"),
		step("", "provider: codex, tools: { builtin: { write: true, edit: true, shell: { allow: [ls] } } }"),
		// The built-in tools of codex, also when empty.
		step("", "provider: codex, tools: { builtin: {} }"),
		step("", "provider: claude, mcp_servers: [{ connection: tracker, bogus: 1 }]"),
		step("", "provider: claude, connection: '${CONN}', model: m"),
		step("", "provider: claude, connection: cle1"),
		step("", "provider: claude, effort: extreme"),
		step("    output_schema: { type: object }\n", "provider: claude"),
		step("    output_schema: { type: string }\n", "provider: claude"),
		step("    output_schema: { type: object, properties: { a: { type: string } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { tool_calls: { type: array } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { a: { type: array, items: { type: object, properties: {} } } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { a: { additionalProperties: { type: string } } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { a: { anyOf: [{ type: object }] } } }\n", "provider: claude"),
		step("    output_schema: { type: object, additionalProperties: false, properties: { a: { contentSchema: { type: object } } } }\n", "provider: claude"),
		step("    container: { image: alpine }\n", "provider: claude"),
		step("    secrets: [TOKEN]\n", "provider: claude"),
		"steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - action: agent.run\n          with: { provider: claude, prompt: hi }\n",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
}

// An entry of harnesses can take the name of a built-in CLI, and then takes
// the keys of its own protocol.
func TestDAGSchemaAgentRunEntryNamedLikeCLI(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for _, name := range []string{"amp", "claude"} {
		head := "harnesses:\n  " + name + ": { protocol: acp, binary: adapter }\nsteps:\n  - action: agent.run\n    with: { provider: " + name + ", prompt: hi, "
		for _, key := range []string{"session: s1", "session_config: [{ mode: plan }]", "mcp_servers: [{ connection: tracker }]"} {
			doc := head + key + " }\n"
			require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
		}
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
