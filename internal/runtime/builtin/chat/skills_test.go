// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"bytes"
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func skillEntry(name, body string) ir.SkillEntry {
	return ir.SkillEntry{Name: name, Description: "About " + name, Body: body}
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
	cfg := &ir.LLMConfig{
		Provider: "local", Model: "m",
		Skills: []ir.SkillEntry{skillEntry("refund", "Refund in 30 days.")},
	}
	ctx := chatRuntimeContext(t, nil)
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
	cfg := &ir.LLMConfig{
		Provider: "local", Model: "m",
		Skills: []ir.SkillEntry{{Name: "deploy", Description: "Deploy with token tok-4242", Body: "Run it."}},
	}
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "/tmp/log",
		runctx.WithSecrets([]string{"DEPLOY_TOKEN=tok-4242"}))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "test"}))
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
	assert.Equal(t, []ir.SkillDefinition{{Name: "deploy", Description: "Deploy with token *******"}},
		executor.GetSkillDefinitions())
}

// A step with an output_schema records load_skill with its source, the
// respond tool with none, and the version of each skill.
func TestStructuredOutputRecordsTheSkills(t *testing.T) {
	t.Parallel()

	step := classifyStep()
	tone := skillEntry("tone", "Be kind.")
	tone.Hash = "h-tone"
	step.LLM.Skills = []ir.SkillEntry{tone}
	provider := &scriptedProvider{responses: []*llmpkg.ChatResponse{respondWith(`{"category":"refund"}`)}}
	run := newStructuredRun(t, step, map[string]*scriptedProvider{"gpt-4o": provider})

	require.NoError(t, run.Run(t))

	sources := make(map[string]string)
	for _, def := range run.executor.GetToolDefinitions() {
		sources[def.Name] = def.Source
	}
	assert.Equal(t, map[string]string{"load_skill": "skills", "respond": ""}, sources)
	assert.Equal(t, []ir.SkillDefinition{{Name: "tone", Description: "About tone", Hash: "h-tone"}},
		run.executor.GetSkillDefinitions())
}

// read_skill_file returns the text of the snapshot, and a secret value of the
// run in that text is masked in the request, as in the rest of the messages.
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
	entry := skillEntry("deploy", "Deploy in two steps.")
	entry.Files = []ir.SkillFile{{Path: "references/steps.md", Size: 26, Text: new("Log in with tok-4242 first")}}
	cfg := &ir.LLMConfig{Provider: "local", Model: "m", Skills: []ir.SkillEntry{entry}}
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "/tmp/log",
		runctx.WithSecrets([]string{"DEPLOY_TOKEN=tok-4242"}))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "test"}))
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
