// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const toolChatHead = `
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      base_url: http://localhost:1
      prompt: hi
`

func loadToolDAG(t *testing.T, tools string) (*ir.LLMConfig, error) {
	t.Helper()
	dag, err := spec.LoadYAML(t.Context(), []byte(toolChatHead+tools))
	if err != nil {
		return nil, err
	}
	require.Len(t, dag.Steps, 1)
	require.NotNil(t, dag.Steps[0].LLM)
	return dag.Steps[0].LLM, nil
}

// Each name of the list form is a DAG entry, in the order written.
func TestToolListFormIsTheDAGEntries(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      tools:
        - refund
        - lookup
`)
	require.NoError(t, err)
	assert.Equal(t, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "refund", DAG: "refund", NameFromDAG: true},
		{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup", NameFromDAG: true},
	}, cfg.ToolEntries)
	assert.True(t, cfg.HasTools())
}

// The list form is valid in the llm block too.
func TestToolListFormInTheLLMBlock(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`
llm:
  provider: local
  model: m
  base_url: http://localhost:1
  tools: [lookup]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	require.NotNil(t, dag.Steps[0].LLM)
	require.Len(t, dag.Steps[0].LLM.ToolEntries, 1)
	assert.Equal(t, "lookup", dag.Steps[0].LLM.ToolEntries[0].DAG)
}

// The llm block of a DAG takes the key dags as the with of a step does.
func TestToolDAGsInTheLLMBlock(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`
llm:
  provider: local
  model: m
  base_url: http://localhost:1
  dags:
    - name: lookup
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`))
	require.NoError(t, err)
	require.NotNil(t, dag.LLM)
	assert.Equal(t, []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}, dag.LLM.ToolEntries)
}

// with.dags of a step parses to DAG entries in the order written. The tool name
// comes from the name of the entry.
func TestToolDAGsAreTheEntries(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      dags:
        - name: refund
        - name: ops.lookup
`)
	require.NoError(t, err)
	assert.Equal(t, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "refund", DAG: "refund"},
		{Kind: ir.ToolEntryDAG, Name: "ops.lookup", DAG: "ops.lookup"},
	}, cfg.ToolEntries)
}

// Each place that takes dags gives the same error for the same mistake: the
// with of a step, the llm block, a step of foreach and the template of a custom
// action.
func TestToolDAGsErrorInEveryPlace(t *testing.T) {
	t.Parallel()

	const chatWith = `
      provider: local
      model: m
      prompt: hi
      dags: [{name: lookup, retries: 3}]
`
	for name, text := range map[string]string{
		"step": `
steps:
  - id: ask
    action: chat.completion
    with:` + chatWith,
		"llm block": `
llm:
  provider: local
  model: m
  dags: [{name: lookup, retries: 3}]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`,
		"foreach": `
steps:
  - id: each
    foreach:
      items: [1]
      steps:
        - id: ask
          action: chat.completion
          with:
            provider: local
            model: m
            prompt: hi
            dags: [{name: lookup, retries: 3}]
`,
		"custom action": `
actions:
  ask:
    input_schema: {type: object}
    template:
      action: chat.completion
      with:` + strings.ReplaceAll(chatWith, "\n      ", "\n        ") + `
steps:
  - id: ask
    action: ask
`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(t.Context(), []byte(text))
			require.Error(t, err)
			assert.Contains(t, err.Error(), `llm.dags[0]: unknown field "retries".`)
		})
	}
}

// A step's limits reach the IR; a step with no key leaves them nil.
func TestToolLimitsReachTheStep(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      dags: [{name: lookup}]
      max_tools: 3
      tool_result_max_bytes: 0
`)
	require.NoError(t, err)
	require.NotNil(t, cfg.MaxTools)
	require.NotNil(t, cfg.ToolResultMaxBytes)
	assert.Equal(t, 3, *cfg.MaxTools)
	assert.Equal(t, 0, *cfg.ToolResultMaxBytes)

	// A step with no key leaves the limits to the configuration.
	cfg, err = loadToolDAG(t, `
      dags: [{name: lookup}]
`)
	require.NoError(t, err)
	assert.Nil(t, cfg.MaxTools)
	assert.Nil(t, cfg.ToolResultMaxBytes)
}

// A limit out of the range of Spec 090 fails validation and names the key, on
// a step and in the llm block of the DAG. A step with no llm of its own takes
// the limits of the llm block.
func TestToolLimitErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ limit, message string }{
		{"max_tools: 0", "max_tools must be at least 1"},
		{"tool_result_max_bytes: -1", "tool_result_max_bytes must not be negative"},
	} {
		_, err := loadToolDAG(t, "      "+tc.limit+"\n")
		require.Error(t, err, tc.limit)
		assert.Contains(t, err.Error(), "llm."+strings.SplitN(tc.limit, ":", 2)[0])
		assert.Contains(t, err.Error(), tc.message)

		_, err = spec.LoadYAML(t.Context(), []byte("llm:\n  provider: local\n  model: m\n  "+tc.limit+"\nsteps:\n  - type: chat\n    messages: [{role: user, content: hi}]\n"))
		require.Error(t, err, tc.limit)
		assert.Contains(t, err.Error(), tc.message)
	}

	dag, err := spec.LoadYAML(t.Context(), []byte("llm:\n  provider: local\n  model: m\n  max_tools: 5\nsteps:\n  - type: chat\n    messages: [{role: user, content: hi}]\n"))
	require.NoError(t, err)
	require.NotNil(t, dag.Steps[0].LLM.MaxTools)
	assert.Equal(t, 5, *dag.Steps[0].LLM.MaxTools)
}

// An error names the path as the author wrote it, and never prints a value
// other than a name.
func TestToolMapErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		tools   string
		message string
	}{
		{"list of objects in place of names", "tools:\n        - {name: lookup}\n", "field 'llm.tools[0]': an item of the list form of tools must be the name of a DAG, got a map"},
		{"blank list item", "tools: [\"  \"]\n", "field 'llm.tools[0]': an item of the list form of tools must be the name of a DAG, got a blank name"},
		{"string in place of the list", "tools: lookup\n", "field 'llm.tools': tools of a chat step must be a list of DAG names, got a string"},
		{"map in tools", "tools:\n        dags:\n          - name: lookup\n", "tools of a chat step must be a list of DAG names, got a map; list the DAG tools in the key dags"},
		{"dags with the list form", "tools: [lookup]\n      dags:\n        - name: other\n", "field 'llm.dags': the list form of tools and the key dags cannot be used together"},
		{"dags not a list", "dags: lookup\n", "field 'llm.dags': dags must be a list of entries, got a string"},
		{"dags a map", "dags:\n        name: lookup\n", "dags must be a list of entries, got a map"},
		{"plain string entry", "dags:\n        - lookup\n", "field 'llm.dags[0]': an entry of dags must be an object with the key name, got a string"},
		{"no name", "dags:\n        - {}\n", "field 'llm.dags[0].name': name is required"},
		{"empty name", "dags:\n        - name: \"\"\n", "name is required"},
		{"name not a string", "dags:\n        - name: {a: 1}\n", "name is required"},
		{"unknown key", "dags:\n        - name: a\n          retries: 3\n", `llm.dags[0]: unknown field "retries".`},
		{"misspelled key", "dags:\n        - nme: a\n", `llm.dags[0]: unknown field "nme". Did you mean "name"?`},
		{"params", "dags:\n        - name: a\n          params: {x: 1}\n", "field 'llm.dags[0].params': fixed inputs of a DAG tool are not supported by this version of Dagu"},
		{"duplicate dags key", "dags: [{name: a}]\n      dags: [{name: b}]\n", `mapping key "dags" already defined`},
		{"duplicate entry key", "dags:\n        - name: a\n          name: b\n", `mapping key "name" already defined`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadToolDAG(t, "      "+tt.tools)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
			assert.NotContains(t, err.Error(), "value:")
		})
	}
}

// Two entries that give the same tool name are a validation error that names
// both paths. A tool name is the name of the entry with each character outside
// [A-Za-z0-9_-] replaced by an underscore.
func TestToolNameRules(t *testing.T) {
	t.Parallel()

	t.Run("names that give one tool name", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      tools:\n        - ops_notify\n        - ops.notify\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `llm.tools[1]`)
		assert.Contains(t, err.Error(), `tool name "ops_notify" is also the tool name of llm.tools[0]`)
	})
	t.Run("same name twice", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      tools:\n        - a\n        - b\n        - a\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `llm.tools[2]`)
		assert.Contains(t, err.Error(), `tool name "a" is also the tool name of llm.tools[0]`)
	})
	t.Run("name above 64 characters", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      tools:\n        - "+strings.Repeat("a", 65)+"\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "above the limit of 64")
	})
	t.Run("name of 64 characters", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      tools:\n        - "+strings.Repeat("a", 64)+"\n")
		require.NoError(t, err)
	})
	t.Run("dags names that give one tool name", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      dags:\n        - name: ops_notify\n        - name: ops.notify\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `llm.dags[1]`)
		assert.Contains(t, err.Error(), `tool name "ops_notify" is also the tool name of llm.dags[0]`)
	})
	t.Run("dags name above 64 characters", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      dags:\n        - name: "+strings.Repeat("a", 65)+"\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "above the limit of 64")
	})
	t.Run("empty name", func(t *testing.T) {
		t.Parallel()
		_, err := loadToolDAG(t, "      tools:\n        - \"\"\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be the name of a DAG")
	})
}
