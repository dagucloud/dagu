// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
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

func loadToolDAG(t *testing.T, tools string, opts ...spec.LoadOption) (*ir.LLMConfig, error) {
	t.Helper()
	dag, err := spec.LoadYAML(t.Context(), []byte(toolChatHead+tools), opts...)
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

func TestToolLimitsReachTheStep(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      dags: [{name: lookup}]
      max_tools: 3
      tool_result_max_bytes: 0
`)
	require.NoError(t, err)
	assert.Equal(t, 3, cfg.GetMaxTools())
	assert.Equal(t, 0, cfg.GetToolResultMaxBytes())

	cfg, err = loadToolDAG(t, `
      dags: [{name: lookup}]
`)
	require.NoError(t, err)
	assert.Equal(t, ir.DefaultMaxTools, cfg.GetMaxTools())
	assert.Equal(t, ir.DefaultToolResultMaxBytes, cfg.GetToolResultMaxBytes())
}

// The limits of the catalog are checked when the DAG loads.
func TestToolLimitErrors(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ tools, message string }{
		"bad max_tools":    {"dags: [{name: a}]\n      max_tools: 0\n", "max_tools must be at least 1"},
		"bad result limit": {"dags: [{name: a}]\n      tool_result_max_bytes: -1\n", "tool_result_max_bytes must not be negative"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadToolDAG(t, "      "+tt.tools)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
		})
	}
}

// On an agent.run step, the entries of dags take params and the tool map takes
// the category mcp. An error names the key.
func TestAgentRunToolEntryErrors(t *testing.T) {
	t.Parallel()

	const head = "provider: claude\n      endpoint:\n        name: test-endpoint\n        model: claude-test\n      prompt: hi\n      "
	tests := []struct {
		name    string
		tools   string
		message string
	}{
		{"unknown key", "dags:\n        - name: a\n          bogus: 1\n", `unknown key "bogus" in an entry of dags; valid keys are name, params`},
		{"if on a dag entry", "dags:\n        - name: a\n          if: [\"true\"]\n", `unknown key "if" in an entry of dags`},
		{"if on an mcp entry", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n            allow: [t]\n            if: [\"true\"]\n", `unknown key "if" in an entry of mcp; valid keys are name, url, headers, allow`},
		{"description on a dag entry", "dags:\n        - name: a\n          description: d\n", `unknown key "description" in an entry of dags`},
		{"params on mcp", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n            allow: [t]\n            params: {a: 1}\n", `unknown key "params" in an entry of mcp`},
		{"from_ai false", "dags:\n        - name: a\n          params:\n            x:\n              from_ai: false\n", "from_ai must be true"},
		{"from_ai unknown key", "dags:\n        - name: a\n          params:\n            x:\n              from_ai: {title: t}\n", `unknown key "title" in from_ai; valid keys are description`},
		{"from_ai with another key", "dags:\n        - name: a\n          params:\n            x:\n              from_ai: true\n              default: 3\n", `unknown key "default" in an input with from_ai; valid keys are from_ai`},
		{"mcp without name", "tools:\n        mcp:\n          - url: http://x\n            allow: [t]\n", "name is required"},
		{"mcp bad name", "tools:\n        mcp:\n          - name: Docs\n            url: http://x\n            allow: [t]\n", "must match"},
		{"mcp with an empty url", "tools:\n        mcp:\n          - name: docs\n            url: \"\"\n            allow: [t]\n", "url must be a non-empty string"},
		{"mcp with a url that is not text", "tools:\n        mcp:\n          - name: docs\n            url: 5\n            allow: [t]\n", "url must be a non-empty string"},
		{"named mcp with headers", "tools:\n        mcp:\n          - name: docs\n            headers: {Authorization: x}\n            allow: [t]\n", "headers is not valid on an mcp entry with no url"},
		{"named mcp without allow", "tools:\n        mcp:\n          - name: docs\n", "allow is required"},
		{"named mcp with a long name", "tools:\n        mcp:\n          - name: a" + strings.Repeat("b", 64) + "\n            allow: [t]\n", "name of an mcp entry with no url must match ^[a-z][a-z0-9-]{0,63}$"},
		{"named mcp named dagu", "tools:\n        mcp:\n          - name: dagu\n            allow: [t]\n", "name of the tool bridge"},
		{"mcp without allow", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n", "allow is required"},
		{"mcp empty allow", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n            allow: []\n", "allow is required"},
		{"mcp bad scheme", "tools:\n        mcp:\n          - name: docs\n            url: ftp://x\n            allow: [t]\n", "http or https"},
		{"mcp timeout", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n            allow: [t]\n            timeout: 5s\n", `unknown key "timeout" in an entry of mcp`},
		{"mcp named dagu", "tools:\n        mcp:\n          - name: dagu\n            url: http://x\n            allow: [t]\n", "name of the tool bridge"},
		{"mcp duplicate name", "tools:\n        mcp:\n          - name: docs\n            url: http://x\n            allow: [t]\n          - name: docs\n            url: http://y\n            allow: [t]\n", `mcp name "docs" is also the name of`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadAgentRunStep(t, t.TempDir(), head+tt.tools)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
		})
	}
}

func TestToolEntryToolNameSanitizesTheName(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "ops_notify", ir.ToolEntry{Name: "ops.notify"}.ToolName())
	assert.Equal(t, "a_b_c", ir.ToolEntry{Name: "a b.c"}.ToolName())
	assert.Equal(t, "keep-this_1", ir.ToolEntry{Name: "keep-this_1"}.ToolName())
}

// A folder named toolsets is an ordinary folder: Dagu does not read it for
// tools.
func TestToolsetsFolderIsNotRead(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "toolsets"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "toolsets", "support.yaml"), []byte("description: d\ntools: [a]\n"), 0o600))
	_, err := loadToolDAG(t, "      tools:\n        toolsets:\n          - name: support\n", spec.WithDAGsDir(dir))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tools of a chat step must be a list of DAG names, got a map")
}

// The step resolves the fixed inputs of a dags entry of an agent.run step when it
// starts. A reference to the output of another step in them orders the steps.
func TestToolEntryReferencesInferDependencies(t *testing.T) {
	t.Parallel()

	const discover = `
steps:
  - id: discover
    run: printf 'URL=http://127.0.0.1:1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: URL
`
	for name, tc := range map[string]struct{ step, field string }{
		"agent dags input": {`
  - id: ask
    action: agent.run
    with:
      provider: claude
      endpoint: { name: test-endpoint, model: claude-test }
      prompt: hi
      dags:
        - { name: lookup, params: { BASE: "${steps.discover.outputs.URL}" } }
`, "steps[1].with.dags[0].params.BASE"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(discover+tc.step), spec.WithDAGsDir(t.TempDir()))
			require.NoError(t, err)
			ask := dag.Steps[1]
			require.Len(t, ask.InferredDepends, 1)
			assert.Equal(t, "discover", ask.InferredDepends[0].Step)
			assert.Equal(t, tc.field, ask.InferredDepends[0].Field)
		})
	}
}
