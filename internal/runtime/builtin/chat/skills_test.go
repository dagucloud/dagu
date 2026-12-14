// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSkill writes the folder dir/<name> of a skill with description, body
// and the files by path, and returns the entry of a run that names it.
func writeSkill(t *testing.T, dir, name, description, body string, files map[string]string) ir.SkillEntry {
	t.Helper()
	folder := filepath.Join(dir, name)
	all := map[string]string{"SKILL.md": "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body + "\n"}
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
	return ir.SkillEntry{Name: name, Description: description, Hash: sk.Hash}
}

// skillRunContext returns the context of a step of a run whose skills
// directory is dir.
func skillRunContext(dir string, opts ...runctx.ContextOption) context.Context {
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "/tmp/log",
		append(opts, runctx.WithSkillsDir(dir))...)
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "test"}))
}

// The tool loop sends the skill sections on each request, returns the body
// of a loaded skill, and keeps the sections out of the saved session.
func TestExecutor_LoadSkillRoundTrip(t *testing.T) {
	t.Parallel()

	var requests []*llmpkg.ChatRequest
	provider := &mockProvider{
		chatFunc: func(_ context.Context, req *llmpkg.ChatRequest) (*llmpkg.ChatResponse, error) {
			requests = append(requests, req)
			if len(requests) == 1 {
				return &llmpkg.ChatResponse{ToolCalls: []llmpkg.ToolCall{{
					ID:       "call-1",
					Type:     "function",
					Function: llmpkg.ToolCallFunction{Name: "load_skill", Arguments: `{"name":"refund"}`},
				}}}, nil
			}
			return &llmpkg.ChatResponse{Content: "done"}, nil
		},
	}
	dir := t.TempDir()
	cfg := &ir.LLMConfig{
		Provider: "local", Model: "m",
		Skills: []ir.SkillEntry{writeSkill(t, dir, "refund", "About refund", "Refund in 30 days.", nil)},
	}
	ctx := skillRunContext(dir)
	registry, err := agenttools.BuildToolRegistry(ctx, cfg)
	require.NoError(t, err)
	var stdout bytes.Buffer
	executor := &Executor{stdout: &stdout, step: ir.Step{LLM: cfg}, toolRegistry: registry}

	err = executor.runWithToolsForModel(ctx, provider,
		[]ir.LLMMessage{{Role: ir.LLMRoleSystem, Content: "You help."}, {Role: ir.LLMRoleUser, Content: "hello"}}, cfg)
	require.NoError(t, err)

	require.Len(t, requests, 2)
	for _, req := range requests {
		assert.Contains(t, req.Messages[0].Content, "- refund: About refund")
		require.Len(t, req.Tools, 1)
		assert.Equal(t, "load_skill", req.Tools[0].Function.Name)
	}
	last := requests[1].Messages[len(requests[1].Messages)-1]
	assert.Equal(t, llmpkg.RoleTool, last.Role)
	assert.Equal(t, "<skill_content name=\"refund\">\nRefund in 30 days.\n</skill_content>", last.Content)

	for _, msg := range executor.GetMessages() {
		assert.NotContains(t, msg.Content, "## Skills")
	}
	assert.Equal(t, "skills", executor.GetToolDefinitions()[0].Source)
	assert.Equal(t, "refund", executor.GetSkillDefinitions()[0].Name)
}

// A secret value of the run in a skill description is masked in the request,
// as in the rest of the messages, and in the skill record of the step.
func TestExecutor_SkillSectionMasksSecrets(t *testing.T) {
	t.Parallel()

	var requests []*llmpkg.ChatRequest
	provider := &mockProvider{
		chatFunc: func(_ context.Context, req *llmpkg.ChatRequest) (*llmpkg.ChatResponse, error) {
			requests = append(requests, req)
			return &llmpkg.ChatResponse{Content: "done"}, nil
		},
	}
	dir := t.TempDir()
	deploy := writeSkill(t, dir, "deploy", "Deploy with token tok-4242", "Run it.", nil)
	cfg := &ir.LLMConfig{Provider: "local", Model: "m", Skills: []ir.SkillEntry{deploy}}
	ctx := skillRunContext(dir, runctx.WithSecrets([]string{"DEPLOY_TOKEN=tok-4242"}))
	registry, err := agenttools.BuildToolRegistry(ctx, cfg)
	require.NoError(t, err)
	var stdout bytes.Buffer
	executor := &Executor{stdout: &stdout, step: ir.Step{LLM: cfg}, toolRegistry: registry}

	err = executor.runWithToolsForModel(ctx, provider,
		[]ir.LLMMessage{{Role: ir.LLMRoleUser, Content: "deploy"}}, cfg)
	require.NoError(t, err)

	require.Len(t, requests, 1)
	system := requests[0].Messages[0].Content
	assert.Contains(t, system, "- deploy: Deploy with token *******")
	assert.NotContains(t, system, "tok-4242")
	assert.Equal(t, []ir.SkillDefinition{{Name: "deploy", Description: "Deploy with token *******", Hash: deploy.Hash}},
		executor.GetSkillDefinitions())
}

// A step with an output_schema records load_skill with its source, the
// respond tool with none, and the version of each skill.
func TestStructuredOutputRecordsTheSkills(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	step := classifyStep()
	tone := writeSkill(t, dir, "tone", "About tone", "Be kind.", nil)
	step.LLM.Skills = []ir.SkillEntry{tone}
	provider := &scriptedProvider{responses: []*llmpkg.ChatResponse{respondWith(`{"category":"refund"}`)}}
	run := newStructuredRunIn(t, skillRunContext(dir), step, map[string]*scriptedProvider{"gpt-4o": provider})

	require.NoError(t, run.Run(t))

	sources := make(map[string]string)
	for _, def := range run.executor.GetToolDefinitions() {
		sources[def.Name] = def.Source
	}
	assert.Equal(t, map[string]string{"load_skill": "skills", "respond": ""}, sources)
	assert.Equal(t, []ir.SkillDefinition{{Name: "tone", Description: "About tone", Hash: tone.Hash}},
		run.executor.GetSkillDefinitions())
}

// read_skill_file returns the text of the file, and a secret value of the run
// in that text is masked in the request, as in the rest of the messages.
func TestExecutor_ReadSkillFileRoundTrip(t *testing.T) {
	t.Parallel()

	var requests []*llmpkg.ChatRequest
	provider := &mockProvider{
		chatFunc: func(_ context.Context, req *llmpkg.ChatRequest) (*llmpkg.ChatResponse, error) {
			requests = append(requests, req)
			if len(requests) == 1 {
				return &llmpkg.ChatResponse{ToolCalls: []llmpkg.ToolCall{{
					ID:   "call-1",
					Type: "function",
					Function: llmpkg.ToolCallFunction{Name: "read_skill_file",
						Arguments: `{"name":"deploy","path":"references/steps.md"}`},
				}}}, nil
			}
			return &llmpkg.ChatResponse{Content: "done"}, nil
		},
	}
	dir := t.TempDir()
	entry := writeSkill(t, dir, "deploy", "About deploy", "Deploy in two steps.",
		map[string]string{"references/steps.md": "Log in with tok-4242 first"})
	cfg := &ir.LLMConfig{Provider: "local", Model: "m", Skills: []ir.SkillEntry{entry}}
	ctx := skillRunContext(dir, runctx.WithSecrets([]string{"DEPLOY_TOKEN=tok-4242"}))
	registry, err := agenttools.BuildToolRegistry(ctx, cfg)
	require.NoError(t, err)
	var stdout bytes.Buffer
	executor := &Executor{stdout: &stdout, step: ir.Step{LLM: cfg}, toolRegistry: registry}

	err = executor.runWithToolsForModel(ctx, provider,
		[]ir.LLMMessage{{Role: ir.LLMRoleUser, Content: "deploy"}}, cfg)
	require.NoError(t, err)

	require.Len(t, requests, 2)
	require.Len(t, requests[0].Tools, 2)
	assert.Equal(t, "read_skill_file", requests[0].Tools[1].Function.Name)
	last := requests[1].Messages[len(requests[1].Messages)-1]
	assert.Equal(t, llmpkg.RoleTool, last.Role)
	assert.Equal(t, "Log in with ******* first", last.Content)
}
