// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// catalogContext builds a run context whose DAG has local DAGs.
func catalogContext(t *testing.T, locals map[string]*ir.DAG) context.Context {
	t.Helper()

	dag := &ir.DAG{Name: "parent", LocalDAGs: locals}
	return runctx.NewContext(context.Background(), dag, "run-1", "/tmp/log")
}

func toolDAG(name, description string) *ir.DAG {
	return &ir.DAG{Name: name, Description: description}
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
