// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// catalogContext builds a run context whose DAG has local DAGs and variables.
func catalogContext(t *testing.T, locals map[string]*ir.DAG, envs ...string) context.Context {
	t.Helper()

	dag := &ir.DAG{Name: "parent", LocalDAGs: locals}
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "/tmp/log", runctx.WithEnvVars(envs...))
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
}

func toolDAG(name, description string, params ...string) *ir.DAG {
	dag := &ir.DAG{Name: name, Description: description}
	for _, param := range params {
		dag.ParamDefs = append(dag.ParamDefs, ir.ParamDef{Name: param, Type: ir.ParamDefTypeString})
	}
	return dag
}

func toolNames(registry *ToolRegistry) []string {
	var names []string
	for _, tool := range registry.ToLLMTools() {
		names = append(names, tool.Function.Name)
	}
	return names
}

// listedEntry returns the entry that the loader builds for a name of the list
// form of tools.
func listedEntry(name string) ir.ToolEntry {
	return ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name, NameFromDAG: true}
}

// dagEntry returns the entry that the loader builds for an entry of the key
// dags.
func dagEntry(name string) ir.ToolEntry {
	return ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name}
}

func TestBuildToolRegistryKeepsTheOrderWritten(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"zeta":  toolDAG("zeta", "Last"),
		"alpha": toolDAG("alpha", "First"),
		"mid":   toolDAG("mid", "Middle"),
	})
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{
		ToolEntries: []ir.ToolEntry{listedEntry("zeta"), listedEntry("alpha"), listedEntry("mid")},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"zeta", "alpha", "mid"}, toolNames(registry))
}

// The tool name of the list form is the name of the loaded DAG, and the DAG
// that a call runs is the one the entry names.
func TestBuildToolRegistryListFormNameComesFromTheDAG(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"lookup-file": toolDAG("lookup", "Look up"),
	})
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry("lookup-file")}})
	require.NoError(t, err)
	assert.Equal(t, []string{"lookup"}, toolNames(registry))
	name, ok := registry.GetDAGName("lookup")
	require.True(t, ok)
	assert.Equal(t, "lookup-file", name)
}

// The tool name of an entry of dags comes from its name, not from the name of
// the loaded DAG.
func TestBuildToolRegistryToolNameComesFromTheEntry(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"ops.refund": toolDAG("Some Other Name", "Refund"),
	})
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{
		ToolEntries: []ir.ToolEntry{dagEntry("ops.refund")},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"ops_refund"}, toolNames(registry))
	name, ok := registry.GetDAGName("ops_refund")
	require.True(t, ok)
	assert.Equal(t, "ops.refund", name)
}

// A DAG with no description gets a generated description.
func TestBuildToolRegistryDefaultDescription(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{"quiet": toolDAG("quiet", "")})
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry("quiet")}})
	require.NoError(t, err)
	assert.Equal(t, "Run the DAG quiet.", registry.ToLLMTools()[0].Function.Description)
}

// A description is sent as the DAG writes it, so the prompt of a step stays
// the same.
func TestBuildToolRegistryKeepsTheDescriptionAsWritten(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{"lookup": toolDAG("lookup", "Look up an order.\n")})
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry("lookup")}})
	require.NoError(t, err)
	assert.Equal(t, "Look up an order.\n", registry.ToLLMTools()[0].Function.Description)
}

func TestBuildToolRegistryNoToolsGivesNil(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{})
	require.NoError(t, err)
	assert.Nil(t, registry)
}

// Two entries whose DAGs have one name give one tool name. The loader sees only
// the names of the entries, so the catalog refuses it and names both entries.
func TestBuildToolRegistryDuplicateToolNameFails(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"a": toolDAG("same", "A"),
		"b": toolDAG("same", "B"),
	})
	_, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry("a"), listedEntry("b")}})
	require.Error(t, err)
	assert.Equal(t, `llm.tools[1]: tool name "same" of dag:b is also the tool name of dag:a`, err.Error())
}

func TestBuildToolRegistryLimitAndNames(t *testing.T) {
	t.Parallel()

	locals := map[string]*ir.DAG{
		"a": toolDAG("a", "A"),
		"b": toolDAG("b", "B"),
		"c": toolDAG("c", "C"),
	}
	two := 2
	one := 1
	entries := []ir.ToolEntry{dagEntry("a"), dagEntry("b"), dagEntry("c")}

	registry, err := BuildToolRegistry(catalogContext(t, locals), &ir.LLMConfig{ToolEntries: entries})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, toolNames(registry))

	_, err = BuildToolRegistry(catalogContext(t, locals), &ir.LLMConfig{ToolEntries: entries, MaxTools: &two})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "3 tools, above max_tools 2")

	_, err = BuildToolRegistry(catalogContext(t, locals), &ir.LLMConfig{ToolEntries: entries[:1], MaxTools: &one})
	require.NoError(t, err)
}

func TestBuildToolRegistryNameAbove64CharactersFails(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("a", 65)
	ctx := catalogContext(t, map[string]*ir.DAG{name: toolDAG(name, "Long")})
	_, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry(name)}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "above the limit of 64")

	// The list form takes the tool name from the loaded DAG, which the loader
	// does not see.
	ctx = catalogContext(t, map[string]*ir.DAG{"short": toolDAG(name, "Long")})
	_, err = BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{listedEntry("short")}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "llm.tools[0]: the tool name")
	assert.Contains(t, err.Error(), "above the limit of 64")
}

func TestTruncateToolText(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "short", truncateToolText("short", 100))
	assert.Equal(t, "whole", truncateToolText("whole", 0), "zero means no limit")

	long := strings.Repeat("a", 200)
	out := truncateToolText(long, 100)
	assert.LessOrEqual(t, len(out), 100)
	assert.Contains(t, out, "[truncated: ")

	multi := strings.Repeat("é", 100)
	out = truncateToolText(multi, 51)
	assert.True(t, strings.ToValidUTF8(out, "") == out, "the cut stays on a character boundary")
	assert.LessOrEqual(t, len(out), 51)

	assert.Equal(t, "aaaa", truncateToolText(long, 4), "a limit below the marker keeps the head")

	// The marker names the bytes that the cut left out.
	text := strings.Repeat("a", 1000)
	out = truncateToolText(text, 100)
	head, marker, found := strings.Cut(out, "\n[truncated: ")
	require.True(t, found)
	assert.Equal(t, fmt.Sprintf("%d bytes omitted]", len(text)-len(head)), marker)
	assert.LessOrEqual(t, len(out), 100)
}

// The executor cuts each result that goes back to the model, an error result
// and its prefix included.
func TestToolExecutorLimitsTheResult(t *testing.T) {
	t.Parallel()

	exec := NewToolExecutor(NewRegistryOfNames(nil), "")
	exec.SetResultLimit(60)
	results := exec.ExecuteToolCalls(t.Context(), []llmpkg.ToolCall{
		{ID: "1", Type: "function", Function: llmpkg.ToolCallFunction{Name: strings.Repeat("x", 500)}},
	})
	require.Len(t, results, 1)
	failed := exec.MessageContent(results[0].Result)
	assert.LessOrEqual(t, len(failed), 60)
	assert.True(t, strings.HasPrefix(failed, "Error: "), failed)
	assert.Contains(t, failed, "[truncated")

	content := exec.MessageContent(ir.ToolResult{Content: strings.Repeat("y", 500)})
	assert.LessOrEqual(t, len(content), 60)
	assert.Contains(t, content, "[truncated")

	exec.SetResultLimit(3)
	assert.Equal(t, "Err", exec.MessageContent(results[0].Result), "a tiny limit cuts the prefix too")
}

func TestBuildToolRegistryParams(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"refund": toolDAG("refund", "Refund", "customer_id", "amount", "note"),
	}, "CUSTOMER=c-42")
	entry := dagEntry("refund")
	entry.Params = map[string]ir.ToolParam{
		"customer_id": {Value: "${CUSTOMER}"},
		"amount":      {FromAI: true, Description: "Amount in euros"},
	}
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
	require.NoError(t, err)

	tool := registry.ToLLMTools()[0]
	properties, _ := tool.Function.Parameters["properties"].(map[string]any)
	assert.NotContains(t, properties, "customer_id")
	assert.Contains(t, properties, "note")
	amount, _ := properties["amount"].(map[string]any)
	assert.Equal(t, "Amount in euros", amount["description"])
	assert.Equal(t, map[string]string{"customer_id": "c-42"}, registry.tools["refund"].Fixed)
}

// An object or list fixed input resolves each text before it becomes JSON, so
// a resolved quote or newline stays escaped and a key stays literal.
func TestBuildToolRegistryParamsKeepJSONValid(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{
		"lookup": toolDAG("lookup", "Lookup", "CONFIG", "TAGS"),
	}, "TITLE=Say \"hi\"\nthen \\ go")
	entry := dagEntry("lookup")
	entry.Params = map[string]ir.ToolParam{
		"CONFIG": {Value: map[string]any{"title": "Re: ${TITLE}", "${TITLE}": 1}},
		"TAGS":   {Value: []any{"${TITLE}!", true}},
	}
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
	require.NoError(t, err)

	fixed := registry.tools["lookup"].Fixed
	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(fixed["CONFIG"]), &config), fixed["CONFIG"])
	assert.Equal(t, map[string]any{"title": "Re: Say \"hi\"\nthen \\ go", "${TITLE}": float64(1)}, config)
	var tags []any
	require.NoError(t, json.Unmarshal([]byte(fixed["TAGS"]), &tags), fixed["TAGS"])
	assert.Equal(t, []any{"Say \"hi\"\nthen \\ go!", true}, tags)
}

func TestApplyFixedArgsWinOverTheModel(t *testing.T) {
	t.Parallel()

	args := map[string]any{"customer_id": "evil", "note": "hi"}
	merged := applyFixedArgs(args, map[string]string{"customer_id": "c-42"})
	assert.Equal(t, map[string]any{"customer_id": "c-42", "note": "hi"}, merged)
	assert.Equal(t, "evil", args["customer_id"], "the caller's map stays unchanged")
	assert.Equal(t, args, applyFixedArgs(args, nil))
	assert.Equal(t, map[string]any{"a": "1"}, applyFixedArgs(nil, map[string]string{"a": "1"}))
}

func TestBuildToolRegistryUnknownParamFails(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{"refund": toolDAG("refund", "Refund", "amount")})
	entry := dagEntry("refund")
	entry.Params = map[string]ir.ToolParam{"bogus": {Value: "x"}}
	_, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "llm.dags[0].params.bogus")
}

// The model can neither see nor set a fixed input: the schema leaves it out,
// also when the tool DAG declares it twice, and an argument that names it in
// any form gets an error result and starts no child run.
func TestExecuteToolCallsRefusesFixedInput(t *testing.T) {
	t.Parallel()

	refund := toolDAG("refund", "Refund", "TARGET", "NOTE", "TARGET")
	refund.ParamDefs[0].Required = true
	ctx := catalogContext(t, map[string]*ir.DAG{"refund": refund})
	entry := dagEntry("refund")
	entry.Params = map[string]ir.ToolParam{"TARGET": {Value: "prod"}}
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
	require.NoError(t, err)

	schema := registry.ToLLMTools()[0].Function.Parameters
	properties, _ := schema["properties"].(map[string]any)
	assert.Equal(t, []string{"NOTE"}, slices.Sorted(maps.Keys(properties)))
	required, _ := schema["required"].([]string)
	assert.NotContains(t, required, "TARGET")

	exec := NewToolExecutor(registry, t.TempDir())
	for _, args := range []string{
		`{"TARGET":"evil"}`,
		`{"NOTE":"a","TARGET":"evil"}`,
		`{"NOTE":"a","target":"evil"}`,
		`{"NOTE":"a"," TARGET":"evil"}`,
		`{"NOTE":"a","NOTE":"b","TARGET":"evil"}`,
		`{"NOTE":"a","TARGET":null}`,
	} {
		results := exec.ExecuteToolCalls(ctx, []llmpkg.ToolCall{
			{ID: "bad", Function: llmpkg.ToolCallFunction{Name: "refund", Arguments: args}},
		})
		require.Len(t, results, 1, args)
		assert.Contains(t, results[0].Result.Error, `tool "refund" has no input "`, args)
		assert.Empty(t, results[0].SubRun.DAGRunID, args)
	}
}

// The check of model inputs counts only the inputs that the model sets. A
// fixed input can reach a command, and an input that the model sets cannot.
func TestBuildToolRegistryChecksOnlyModelInputs(t *testing.T) {
	t.Parallel()

	const params = "name: tool\nparams:\n  - name: TARGET\n    type: string\n  - name: Q\n    type: string\n"
	for name, tc := range map[string]struct {
		run    string
		params map[string]ir.ToolParam
		want   string
	}{
		"fixed input in a command": {"echo ${params.TARGET}", map[string]ir.ToolParam{"TARGET": {Value: "prod"}}, ""},
		"open input in a command":  {"echo ${params.TARGET}", nil, "refers to ${params.TARGET}"},
		"from_ai input":            {"echo ${params.TARGET}", map[string]ir.ToolParam{"TARGET": {FromAI: true}}, "refers to ${params.TARGET}"},
		"model input beside fixed": {"echo ${params.Q}", map[string]ir.ToolParam{"TARGET": {Value: "prod"}}, "refers to ${params.Q}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool, err := spec.LoadYAML(context.Background(), []byte(params+"steps:\n  - id: s\n    run: "+tc.run+"\n"))
			require.NoError(t, err)
			entry := dagEntry("tool")
			entry.Params = tc.params
			_, err = BuildToolRegistry(catalogContext(t, map[string]*ir.DAG{"tool": tool}), &ir.LLMConfig{ToolEntries: []ir.ToolEntry{entry}})
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// The record of the catalog gives the source of each tool and keeps the fixed
// inputs out of the schemas.
func TestToolDefinitionsRecordTheSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx := skillsContext(t, dir, map[string]*ir.DAG{
		"refund": toolDAG("refund", "Refund", "customer_id", "amount"),
		"lookup": toolDAG("lookup", "Lookup"),
	})
	refund := dagEntry("refund")
	refund.Params = map[string]ir.ToolParam{"customer_id": {Value: "c-42"}}
	registry, err := BuildToolRegistry(ctx, &ir.LLMConfig{
		ToolEntries: []ir.ToolEntry{refund, listedEntry("lookup")},
		Skills:      []ir.SkillEntry{writeSkill(t, dir, "tone", "Be kind.", nil)},
	})
	require.NoError(t, err)

	definitions := registry.ToolDefinitions()
	sources := make(map[string]string, len(definitions))
	for _, def := range definitions {
		sources[def.Name] = def.Source
	}
	assert.Equal(t, map[string]string{"refund": "dag:refund", "lookup": "dag:lookup", "load_skill": "skills"}, sources)
	record, err := json.Marshal(definitions)
	require.NoError(t, err)
	assert.Contains(t, string(record), "amount")
	assert.NotContains(t, string(record), "customer_id")
	assert.NotContains(t, string(record), "c-42")
}
