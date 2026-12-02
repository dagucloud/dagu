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

func TestToolMapErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		tools   string
		message string
	}{
		{"list of objects in place of names", "tools:\n        - {name: lookup}\n", "must be the name of a DAG"},
		{"string in place of the list", "tools: lookup\n", "tools must be a list of DAG names"},
		{"map in tools", "tools:\n        dags:\n          - name: lookup\n", "tools must be a list of DAG names, got a map"},
		{"dags with the list form", "tools: [lookup]\n      dags:\n        - name: other\n", `key "dags" and key "tools" contradict each other`},
		{"dags not a list", "dags: lookup\n", "dags must be a list of entries"},
		{"dags a map", "dags:\n        name: lookup\n", "dags must be a list of entries, got a map"},
		{"plain string entry", "dags:\n        - lookup\n", "an entry of dags must be an object"},
		{"no name", "dags:\n        - {}\n", "name is required"},
		{"empty name", "dags:\n        - name: \"\"\n", "name is required"},
		{"unknown key", "dags:\n        - name: a\n          bogus: 1\n", `unknown key "bogus" in an entry of dags; valid keys are name`},
		{"params", "dags:\n        - name: a\n          params: {x: 1}\n", `unknown key "params" in an entry of dags`},
		{"duplicate dags key", "dags: [{name: a}]\n      dags: [{name: b}]\n", `mapping key "dags" already defined`},
		{"duplicate entry key", "dags:\n        - name: a\n          name: b\n", `mapping key "name" already defined`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadToolDAG(t, "      "+tt.tools)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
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
