// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const toolsDAGHead = `
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
`

func TestDAGSchemaToolDAGs(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, toolsDAGHead+`
      dags:
        - name: lookup
        - name: ops.refund
`)
	require.NoError(t, resolved.Validate(doc))
}

// The list form of main, a list of DAG names, stays valid. It is deprecated.
func TestDAGSchemaToolListForm(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, toolsDAGHead+`
      tools:
        - lookup
        - refund
`)
	require.NoError(t, resolved.Validate(doc))

	llmDoc := mustParseYAMLDocument(t, `
llm:
  provider: local
  model: m
  tools: [lookup]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`)
	require.NoError(t, resolved.Validate(llmDoc))
}

func TestDAGSchemaRejectsBadToolLists(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for name, tools := range map[string]string{
		"list of objects":         "- name: lookup",
		"list with an empty name": "- ''",
		"string in place of list": "lookup",
		"map in tools":            "dags:\n          - name: lookup",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, toolsDAGHead+"      tools:\n        "+tools+"\n")
			require.Error(t, resolved.Validate(doc))
		})
	}

	// The list form and dags in one with contradict each other.
	doc := mustParseYAMLDocument(t, toolsDAGHead+"      tools: [a]\n      dags: [{name: b}]\n")
	require.Error(t, resolved.Validate(doc))
}

// The key dags of the with holds the DAG tools. Its entries have the keys name
// and params.
func TestDAGSchemaRejectsBadDAGEntries(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for name, dags := range map[string]string{
		"map in place of list":    "{ name: lookup }",
		"plain string entry":      "- lookup",
		"no name":                 "- {}",
		"blank name":              "- name: ' '",
		"unknown key":             "- name: a\n          bogus: 1",
		"description on an entry": "- name: a\n          description: d",
		"name too long":           "- name: " + strings.Repeat("a", 65),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, toolsDAGHead+"      dags:\n        "+dags+"\n")
			require.Error(t, resolved.Validate(doc))
		})
	}

	// The llm block takes the key dags in the same way.
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, `
llm:
  provider: local
  model: m
  dags: [{ name: lookup }]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`)))
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, `
llm:
  provider: local
  model: m
  dags: [{ name: lookup, params: { A: b } }]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`)))
}

// The schema takes the limits of Spec 090 on the with of a step and in the llm
// block, with the bounds that dagu validate applies.
func TestDAGSchemaToolLimits(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, toolsDAGHead+"      max_tools: 1\n      tool_result_max_bytes: 0\n")))
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, `
llm:
  provider: local
  model: m
  max_tools: 8
  tool_result_max_bytes: 1024
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`)))
	for name, limit := range map[string]string{
		"zero tools":      "max_tools: 0",
		"negative result": "tool_result_max_bytes: -1",
		"string tools":    "max_tools: many",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, toolsDAGHead+"      "+limit+"\n")
			require.Error(t, resolved.Validate(doc))
		})
	}
}

// The schema takes the params that the loader takes: a fixed value of any
// kind, or an object whose only key is from_ai.
func TestDAGSchemaToolParams(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	validate := func(params string) error {
		return resolved.Validate(mustParseYAMLDocument(t, toolsDAGHead+"      dags:\n        - name: a\n          params: "+params+"\n"))
	}
	for _, params := range []string{
		"{A: b, N: 1, L: [x], O: {k: v}}",
		"{A: {from_ai: true}}",
		"{A: {from_ai: {}}}",
		"{A: {from_ai: {description: Amount in euros}}}",
		"{A: {rule: {from_ai: true, mode: strict}}}",
	} {
		require.NoError(t, validate(params), params)
	}
	for _, params := range []string{
		"[A]",
		"{' ': b}",
		"{A: {from_ai: false}}",
		"{A: {from_ai: true, mode: strict}}",
		"{A: {from_ai: {description: d}, description: d}}",
		"{A: {from_ai: yes please}}",
		"{A: {from_ai: {descripton: d}}}", //nolint:misspell // the typo is the input under test
		"{A: {from_ai: {description: ' '}}}",
		"{A: {from_ai: {description: 1}}}",
	} {
		require.Error(t, validate(params), params)
	}
}

// The skills key lists the names of skill folders, with the name rule of Spec 096:
// 1 to 64 lower case letters, digits and single hyphens, with no hyphen at an
// edge. An object item is not valid.
func TestDAGSchemaSkills(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, toolsDAGHead+`
      skills:
        - refund-policy
        - tone-of-voice
        - 2fa-steps
        - `+strings.Repeat("a", 64)+`
`)
	require.NoError(t, resolved.Validate(doc))

	llmDoc := mustParseYAMLDocument(t, `
llm:
  provider: local
  model: m
  skills: [refund-policy]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`)
	require.NoError(t, resolved.Validate(llmDoc))

	browserDoc := mustParseYAMLDocument(t, `
steps:
  - id: invoice
    action: browser.run
    with:
      llm:
        provider: openai
        model: gpt-5
        skills: [tone]
      url: https://portal.example.com
      do:
        - act: Sign in
`)
	require.Error(t, resolved.Validate(browserDoc), "only chat.completion takes skills")

	for name, skills := range map[string]string{
		"bad name":      "- Refund_Policy",
		"double hyphen": "- a--b",
		"edge hyphen":   "- a-",
		"too long":      "- " + strings.Repeat("a", 65),
		"object item":   "- skill: a",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, toolsDAGHead+"      skills:\n        "+skills+"\n")
			require.Error(t, resolved.Validate(doc))
		})
	}
}
