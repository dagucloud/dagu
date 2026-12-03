// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func skillEntry(name, body string) ir.SkillEntry {
	return ir.SkillEntry{Name: name, Description: "About " + name, Body: body}
}

func callSkillTool(t *testing.T, exec *ToolExecutor, tool, args string) ir.ToolResult {
	t.Helper()
	results := exec.ExecuteToolCalls(context.Background(), []llmpkg.ToolCall{{
		ID: "c", Function: llmpkg.ToolCallFunction{Name: tool, Arguments: args},
	}})
	require.Len(t, results, 1)
	return results[0].Result
}

func TestBuildToolRegistrySkillsAddLoadSkill(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{
		skillEntry("refund", "Refund in 30 days."), skillEntry("tone", "Be kind."),
	}})
	require.NoError(t, err)
	require.NotNil(t, registry)
	assert.Equal(t, []string{"load_skill"}, toolNames(registry))

	tools := registry.ToLLMTools()
	require.Len(t, tools, 1)
	properties, _ := tools[0].Function.Parameters["properties"].(map[string]any)
	name, _ := properties["name"].(map[string]any)
	assert.Equal(t, []any{"refund", "tone"}, name["enum"])

	text := registry.SkillSet().systemText()
	assert.Contains(t, text, "## Skills\n")
	assert.Contains(t, text, "`load_skill`")
	assert.Contains(t, text, "- refund: About refund")
	assert.Contains(t, text, "- tone: About tone")
	assert.NotContains(t, text, "Refund in 30 days.", "the section lists the skills and holds no body")
}

// The catalog record names the source of load_skill, and the skill record of
// the run lists each skill that the step offered.
func TestBuildToolRegistrySkillsRecord(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{
		skillEntry("refund", "Refund in 30 days."), skillEntry("tone", "Be kind."),
	}})
	require.NoError(t, err)
	definitions := registry.ToolDefinitions()
	require.Len(t, definitions, 1)
	assert.Equal(t, "skills", definitions[0].Source)
	assert.Equal(t, []ir.SkillDefinition{
		{Name: "refund", Description: "About refund"},
		{Name: "tone", Description: "About tone"},
	}, registry.SkillSet().Definitions())

	none, err := BuildToolRegistry(catalogContext(t, map[string]*ir.DAG{"a": toolDAG("a", "A")}),
		&ir.LLMConfig{ToolEntries: []ir.ToolEntry{dagEntry("a")}})
	require.NoError(t, err)
	assert.Nil(t, none.SkillSet().Definitions())
	assert.False(t, none.HasTool("load_skill"))
}

func TestBuildToolRegistryNoSkillGivesNoSection(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, map[string]*ir.DAG{"a": toolDAG("a", "A")}),
		&ir.LLMConfig{ToolEntries: []ir.ToolEntry{dagEntry("a")}})
	require.NoError(t, err)
	assert.Empty(t, registry.SkillSet().systemText())
	assert.Equal(t, []string{"a"}, toolNames(registry))
}

func TestBuildToolRegistryLoadSkillCountsAgainstMaxTools(t *testing.T) {
	t.Parallel()

	ctx := catalogContext(t, map[string]*ir.DAG{"lookup": toolDAG("lookup", "Look up")})
	limit := 1
	_, err := BuildToolRegistry(ctx, &ir.LLMConfig{
		ToolEntries: []ir.ToolEntry{dagEntry("lookup")},
		Skills:      []ir.SkillEntry{skillEntry("refund", "Body")},
		MaxTools:    &limit,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 tools, above max_tools 1")
}

func TestSkillSetApplyAddsToTheFirstSystemMessage(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{skillEntry("refund", "Body")}})
	require.NoError(t, err)
	set := registry.SkillSet()

	keep := func(text string) string { return text }
	msgs := set.Apply([]llmpkg.Message{
		{Role: llmpkg.RoleSystem, Content: "You help."},
		{Role: llmpkg.RoleUser, Content: "hi"},
	}, keep)
	require.Len(t, msgs, 2)
	assert.True(t, strings.HasPrefix(msgs[0].Content, "You help.\n\n## Skills"))

	msgs = set.Apply([]llmpkg.Message{{Role: llmpkg.RoleUser, Content: "hi"}}, keep)
	require.Len(t, msgs, 2)
	assert.Equal(t, llmpkg.RoleSystem, msgs[0].Role)
	assert.True(t, strings.HasPrefix(msgs[0].Content, "## Skills"))

	var none *SkillSet
	original := []llmpkg.Message{{Role: llmpkg.RoleUser, Content: "hi"}}
	assert.Equal(t, original, none.Apply(original, keep))
}

func TestExecutor_LoadSkillRejectsAnUnknownName(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{skillEntry("refund", "Body")}})
	require.NoError(t, err)
	result := callSkillTool(t, NewToolExecutor(registry, ""), "load_skill", `{"name":"nope"}`)
	assert.Contains(t, result.Error, `skill "nope" is not available; available skills: refund`)
}

func TestExecutor_LoadSkillResultIsTruncated(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{skillEntry("big", strings.Repeat("x", 500))}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")
	exec.SetResultLimit(100)
	content := exec.MessageContent(callSkillTool(t, exec, "load_skill", `{"name":"big"}`))
	assert.LessOrEqual(t, len(content), 100)
	assert.Contains(t, content, "[truncated:")
}

// Spec 090: load_skill returns the body of the skill on each call.
func TestExecutor_LoadSkillReturnsTheBodyEachTime(t *testing.T) {
	t.Parallel()

	registry, err := BuildToolRegistry(catalogContext(t, nil), &ir.LLMConfig{Skills: []ir.SkillEntry{skillEntry("refund", "Refund in 30 days.")}})
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")

	first := callSkillTool(t, exec, "load_skill", `{"name":"refund"}`)
	assert.Equal(t, "<skill_content name=\"refund\">\nRefund in 30 days.\n</skill_content>", first.Content)
	again := callSkillTool(t, exec, "load_skill", `{"name":"refund"}`)
	assert.Equal(t, first.Content, again.Content)
}

// The check of the inputs of a tool DAG reads its YAML again. The skills of
// that DAG need no skills directory there.
func TestBuildToolRegistryToolDAGWithSkills(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	folder := filepath.Join(dir, spec.SkillsDirName, "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"),
		[]byte("---\nname: tone\ndescription: Rules of the voice\n---\nBe kind.\n"), 0o600))
	helper, err := spec.LoadYAML(t.Context(), []byte(`
params:
  - TOPIC
llm:
  provider: local
  model: m
  skills: [tone]
steps:
  - command: echo hi
`), spec.WithName("helper"), spec.WithDAGsDir(dir))
	require.NoError(t, err)

	registry, err := BuildToolRegistry(catalogContext(t, map[string]*ir.DAG{"helper": helper}),
		&ir.LLMConfig{ToolEntries: []ir.ToolEntry{dagEntry("helper")}})
	require.NoError(t, err)
	assert.Equal(t, []string{"helper"}, toolNames(registry))
}
