// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSkill writes the folder dir/<name> of a skill described "About
// <name>", with body and the files by path, and returns the entry of a run
// that names it.
func writeSkill(t *testing.T, dir, name, body string, files map[string]string) ir.SkillEntry {
	t.Helper()
	folder := filepath.Join(dir, name)
	all := map[string]string{"SKILL.md": "---\nname: " + name + "\ndescription: About " + name + "\n---\n" + body + "\n"}
	for rel, content := range files {
		all[rel] = content
	}
	for rel, content := range all {
		path := filepath.Join(folder, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	sk, err := skill.Read(folder)
	require.NoError(t, err)
	require.NoError(t, sk.Err())
	return ir.SkillEntry{Name: name, Description: "About " + name, Hash: sk.Hash}
}

// skillsContext is catalogContext for a run whose skills directory is dir.
func skillsContext(t *testing.T, dir string, locals map[string]*ir.DAG) context.Context {
	t.Helper()
	dag := &ir.DAG{Name: "parent", LocalDAGs: locals}
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "/tmp/log", runctx.WithSkillsDir(dir))
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
}

// skillRegistry builds the catalog of a step whose skills directory holds a
// skill of each name with its body, in that order.
func skillRegistry(t *testing.T, bodies ...string) (*ToolRegistry, error) {
	t.Helper()
	dir := t.TempDir()
	var skills []ir.SkillEntry
	for i := 0; i < len(bodies); i += 2 {
		skills = append(skills, writeSkill(t, dir, bodies[i], bodies[i+1], nil))
	}
	return BuildToolRegistry(skillsContext(t, dir, nil), &ir.LLMConfig{Skills: skills})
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

	registry, err := skillRegistry(t, "refund", "Refund in 30 days.", "tone", "Be kind.")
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

	dir := t.TempDir()
	ctx := skillsContext(t, dir, map[string]*ir.DAG{"lookup": toolDAG("lookup", "Look up")})
	limit := 1
	_, err := BuildToolRegistry(ctx, &ir.LLMConfig{
		ToolEntries: []ir.ToolEntry{dagEntry("lookup")},
		Skills:      []ir.SkillEntry{writeSkill(t, dir, "refund", "Body", nil)},
		MaxTools:    &limit,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 tools, above max_tools 1")
}

func TestSkillSetApplyAddsToTheFirstSystemMessage(t *testing.T) {
	t.Parallel()

	registry, err := skillRegistry(t, "refund", "Body")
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

	registry, err := skillRegistry(t, "refund", "Body")
	require.NoError(t, err)
	result := callSkillTool(t, NewToolExecutor(registry, ""), "load_skill", `{"name":"nope"}`)
	assert.Contains(t, result.Error, `skill "nope" is not available; available skills: refund`)
}

func TestExecutor_LoadSkillResultIsTruncated(t *testing.T) {
	t.Parallel()

	registry, err := skillRegistry(t, "big", strings.Repeat("x", 500))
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

	registry, err := skillRegistry(t, "refund", "Refund in 30 days.")
	require.NoError(t, err)
	exec := NewToolExecutor(registry, "")

	first := callSkillTool(t, exec, "load_skill", `{"name":"refund"}`)
	assert.Equal(t, "<skill_content name=\"refund\">\nRefund in 30 days.\n</skill_content>", first.Content)
	again := callSkillTool(t, exec, "load_skill", `{"name":"refund"}`)
	assert.Equal(t, first.Content, again.Content)
}

// Spec 090, "Skill list": a step reads each skill as the skills directory
// holds it when the step starts, also after an edit since the DAG loaded, and
// records the version it read. A skill that is gone fails the step, and the
// error names the skill.
func TestBuildToolRegistryReadsTheSkillAsItIsNow(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	loaded := writeSkill(t, dir, "refund", "Refund in 30 days.", nil)
	edited := writeSkill(t, dir, "refund", "Refund in 60 days.", nil)
	require.NotEqual(t, loaded.Hash, edited.Hash)

	cfg := &ir.LLMConfig{Skills: []ir.SkillEntry{loaded}}
	registry, err := BuildToolRegistry(skillsContext(t, dir, nil), cfg)
	require.NoError(t, err)
	got := callSkillTool(t, NewToolExecutor(registry, ""), "load_skill", `{"name":"refund"}`)
	assert.Contains(t, got.Content, "Refund in 60 days.")
	keep := func(text string) string { return text }
	assert.Equal(t, []ir.SkillDefinition{{Name: "refund", Description: "About refund", Hash: edited.Hash}},
		registry.SkillSet().Definitions(keep))

	require.NoError(t, os.RemoveAll(filepath.Join(dir, "refund")))
	_, err = BuildToolRegistry(skillsContext(t, dir, nil), cfg)
	assert.EqualError(t, err, `skill "refund" no longer exists in the skills directory`)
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
