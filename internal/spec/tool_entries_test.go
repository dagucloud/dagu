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
		{"params not a map", "dags:\n        - name: a\n          params: [x]\n", "field 'llm.dags[0].params': params must be a map from an input name to a value"},
		{"blank input name", "dags:\n        - name: a\n          params: {\" \": secret-text}\n", "field 'llm.dags[0].params': an input name must not be empty"},
		{"from_ai false", "dags:\n        - name: a\n          params: {x: {from_ai: false}}\n", "field 'llm.dags[0].params.x.from_ai': from_ai must be true or an object"},
		{"from_ai a string", "dags:\n        - name: a\n          params: {x: {from_ai: yes please}}\n", "field 'llm.dags[0].params.x.from_ai': from_ai must be true or an object"},
		{"from_ai unknown key", "dags:\n        - name: a\n          params: {x: {from_ai: {descripton: d}}}\n", `llm.dags[0].params.x.from_ai: unknown field "descripton". Did you mean "description"?`}, //nolint:misspell // the typo is the input under test
		{"blank description", "dags:\n        - name: a\n          params: {x: {from_ai: {description: \" \"}}}\n", "field 'llm.dags[0].params.x.from_ai.description': description must be a non-empty string"},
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

func TestToolEntryDAGKeys(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      dags:
        - name: refund
          params:
            customer_id: ${CUSTOMER}
            amount:
              from_ai:
                description: Amount in euros
            note:
              from_ai: true
`)
	require.NoError(t, err)
	entry := cfg.ToolEntries[0]
	assert.Equal(t, "refund", entry.Name)
	assert.Equal(t, ir.ToolParam{Value: "${CUSTOMER}"}, entry.Params["customer_id"])
	assert.Equal(t, ir.ToolParam{FromAI: true, Description: "Amount in euros"}, entry.Params["amount"])
	assert.Equal(t, ir.ToolParam{FromAI: true}, entry.Params["note"])
}

// An object with the key from_ai takes no other key. The error names the
// input and the other key, and never a value (Spec 090, "params").
func TestToolEntryKeyBesideFromAI(t *testing.T) {
	t.Parallel()

	for name, params := range map[string]string{
		"description beside true":   "{x: {from_ai: true, description: secret-text}}",
		"description beside object": "{x: {from_ai: {description: d}, description: secret-text}}",
		"description beside false":  "{x: {from_ai: false, description: secret-text}}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadToolDAG(t, "      dags:\n        - name: a\n          params: "+params+"\n")
			require.Error(t, err)
			assert.Contains(t, err.Error(), `field 'llm.dags[0].params.x': an input with from_ai cannot have the key "description"`)
			assert.NotContains(t, err.Error(), "secret-text")
		})
	}
}

// The key from_ai counts only at the top of an input. An object deeper in a
// fixed value may hold it, and stays fixed data.
func TestToolEntryNestedFromAIIsFixed(t *testing.T) {
	t.Parallel()

	cfg, err := loadToolDAG(t, `
      dags:
        - name: refund
          params:
            config: {rule: {from_ai: true, mode: strict}}
`)
	require.NoError(t, err)
	assert.Equal(t, ir.ToolParam{Value: map[string]any{"rule": map[string]any{"from_ai": true, "mode": "strict"}}}, cfg.ToolEntries[0].Params["config"])
}

// The step resolves the fixed inputs of a dags entry when it starts, the text
// of an object or list value included. A reference to the output of another
// step in them orders the steps.
func TestToolEntryReferencesInferDependencies(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ params, field string }{
		"string input": {`{ BASE: "${steps.discover.outputs.URL}" }`, "steps[1].llm.dags[0].params.BASE"},
		"object input": {`{ CONFIG: { base: "${steps.discover.outputs.URL}" } }`, "steps[1].llm.dags[0].params.CONFIG.base"},
		"list input":   {`{ URLS: [a, "${steps.discover.outputs.URL}"] }`, "steps[1].llm.dags[0].params.URLS[1]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: discover
    run: printf 'URL=http://127.0.0.1:1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: URL
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      dags:
        - { name: lookup, params: `+tc.params+` }
`), spec.WithDAGsDir(t.TempDir()))
			require.NoError(t, err)
			ask := dag.Steps[1]
			require.Len(t, ask.InferredDepends, 1)
			assert.Equal(t, "discover", ask.InferredDepends[0].Step)
			assert.Equal(t, tc.field, ask.InferredDepends[0].Field)
		})
	}
}

// The step resolves the fixed inputs of a dags entry of an agent.run step when it
// starts. A reference to the output of another step in them orders the steps.
func TestAgentRunToolEntryReferencesInferDependencies(t *testing.T) {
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

// A fixed input cannot refer to a secret, by its name or by the variable that
// an env secret reads: the child run keeps its params unmasked. The rule holds
// with or without step scope, and gives one error.
func TestToolEntryFixedInputRefusesSecret(t *testing.T) {
	t.Parallel()

	const secrets = `
secrets:
  - name: TOKEN
    provider: env
    key: SRC_TOKEN
`
	chat := func(stepKeys, params string) string {
		return secrets + `
steps:
  - id: ask
    action: chat.completion` + stepKeys + `
    with:
      provider: local
      model: m
      prompt: hi
      dags:
        - name: lookup
          params: ` + params + "\n"
	}
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"secret", chat("", "{ AUTH: 'Bearer ${TOKEN}' }"),
			`field 'steps[0].llm.dags[0].params.AUTH': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
		{"source variable", chat("", "{ AUTH: $SRC_TOKEN }"),
			`field 'steps[0].llm.dags[0].params.AUTH': step "ask": a fixed input of a DAG tool cannot refer to the variable "SRC_TOKEN", the source of the secret "TOKEN"`},
		{"text in an object", chat("", "{ CONFIG: { auth: '${TOKEN}' } }"),
			`field 'steps[0].llm.dags[0].params.CONFIG.auth': step "ask"`},
		{"JSON path", chat("", "{ KEY: '${TOKEN.private_key}' }"),
			`field 'steps[0].llm.dags[0].params.KEY': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
		{"JSON path in an object", chat("", "{ CONFIG: { key: '${TOKEN.private_key}' } }"),
			`field 'steps[0].llm.dags[0].params.CONFIG.key': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
		{"JSON path into the source variable", chat("", "{ KEY: '${SRC_TOKEN.private_key}' }"),
			`field 'steps[0].llm.dags[0].params.KEY': step "ask": a fixed input of a DAG tool cannot refer to the variable "SRC_TOKEN", the source of the secret "TOKEN"`},
		{"step that lists the secret", chat("\n    secrets: [TOKEN]", "{ AUTH: '${TOKEN}' }"),
			`field 'steps[0].llm.dags[0].params.AUTH': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
		{"step scope without the secret", chat("\n    secrets: []", "{ AUTH: '${TOKEN}' }"),
			`field 'steps[0].llm.dags[0].params.AUTH': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
		{"llm block", secrets + `
llm:
  provider: local
  model: m
  dags: [{ name: lookup, params: { AUTH: '${TOKEN}' } }]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
`, `field 'steps[0].llm.dags[0].params.AUTH': step "ask": a fixed input of a DAG tool cannot refer to the secret "TOKEN"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, 1, strings.Count(err.Error(), `the secret "TOKEN"`), err.Error())
			assert.NotContains(t, err.Error(), "value:")
		})
	}

	// A fixed input that refers to a variable that is not a secret loads.
	_, err := spec.LoadYAML(t.Context(), []byte(chat("", "{ CUSTOMER: '${CUSTOMER_ID}' }")))
	require.NoError(t, err)
}
