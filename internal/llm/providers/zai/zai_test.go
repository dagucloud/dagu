// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package zai

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/llm/llmtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Z.AI thinking is a toggle: effort none disables it and any other level
// enables it.
func TestBuildRequestBody_Thinking(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	tests := []struct {
		name     string
		thinking *llm.ThinkingRequest
		expected any
	}{
		{name: "NoThinking"},
		{name: "Disabled", thinking: &llm.ThinkingRequest{Effort: llm.ThinkingEffortHigh}},
		{name: "Unset", thinking: &llm.ThinkingRequest{Enabled: true}, expected: map[string]any{"type": "enabled"}},
		{name: "Minimal", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMinimal}, expected: map[string]any{"type": "enabled"}},
		{name: "Max", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMax}, expected: map[string]any{"type": "enabled"}},
		{name: "None", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortNone}, expected: map[string]any{"type": "disabled"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := &llm.ChatRequest{
				Model:    "glm-5",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				Thinking: tt.thinking,
			}
			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			assert.Equal(t, tt.expected, parsed["thinking"])
		})
	}
}

// An error sent after the 200 status must fail the stream, even when text has
// already arrived.
func TestStreamResponse_Error(t *testing.T) {
	t.Parallel()

	stream := `data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n\n" +
		`data: {"error":{"code":503,"message":"upstream overloaded"}}` + "\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var got []llm.StreamEvent
	for event := range events {
		got = append(got, event)
	}

	require.Len(t, got, 2)
	assert.Equal(t, "partial", got[0].Delta)
	assert.True(t, got[1].Done)
	require.ErrorContains(t, got[1].Error, "upstream overloaded")
	assert.True(t, llm.IsRetryable(got[1].Error))
}

func TestStreamResponse_PrematureEOF(t *testing.T) {
	t.Parallel()

	stream := `data: {"choices":[{"delta":{"content":"partial"}}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}` + "\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var got []llm.StreamEvent
	for event := range events {
		got = append(got, event)
	}

	require.Len(t, got, 2)
	assert.Equal(t, "partial", got[0].Delta)
	assert.True(t, got[1].Done)
	require.ErrorIs(t, got[1].Error, llm.ErrStreamClosed)
	assert.True(t, llm.IsRetryable(got[1].Error))
	require.NotNil(t, got[1].Usage)
	assert.Equal(t, 10, got[1].Usage.PromptTokens)
}

type usageRecords []llm.UsageRecord

func (r *usageRecords) RecordLLMUsage(record llm.UsageRecord) { *r = append(*r, record) }

// A refusal is a final, non-retryable error so a step can fall back to its
// next model, and its billed usage is still recorded; answer text takes
// precedence over a refusal.
func TestChat_Refusal(t *testing.T) {
	t.Parallel()

	server := &llmtest.Server{
		Path: defaultChatEndpoint,
		Responses: []string{
			`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"I cannot assist with that."},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"Allowed response","refusal":"ignored"},"finish_reason":"stop"}]}`,
		},
	}
	provider, err := New(llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	req := &llm.ChatRequest{
		Model:    "glm-4",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}},
	}

	var records usageRecords
	_, err = provider.Chat(llm.WithUsageSink(context.Background(), &records), req)
	require.ErrorContains(t, err, "declined the request: I cannot assist with that.")
	assert.False(t, llm.ShouldRetryRequest(context.Background(), err))
	assert.Equal(t, usageRecords{{Provider: "zai", Model: "glm-4", Usage: llm.Usage{
		PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
	}}}, records)

	resp, err := provider.Chat(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "Allowed response", resp.Content)
}

// A stream with only refusal text ends in a non-retryable error that keeps
// the reported usage; answer text takes precedence over a refusal.
func TestStreamResponse_Refusal(t *testing.T) {
	t.Parallel()

	const finish = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}` + "\n\n" +
		"data: [DONE]\n\n"
	tests := []struct {
		name      string
		stream    string
		wantDelta string
		wantErr   string
	}{
		{
			name: "RefusalOnly",
			stream: `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":null,"refusal":"I cannot "}}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"refusal":"assist with that."}}]}` + "\n\n" + finish,
			wantErr: "declined the request: I cannot assist with that.",
		},
		{
			name: "AnswerWithRefusal",
			stream: `data: {"choices":[{"index":0,"delta":{"refusal":"ignored"}}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"content":"Hello"}}]}` + "\n\n" + finish,
			wantDelta: "Hello",
		},
		{
			name: "ReasoningWithRefusal",
			stream: `data: {"choices":[{"index":0,"delta":{"reasoning_content":"Thinking"}}]}` + "\n\n" +
				`data: {"choices":[{"index":0,"delta":{"refusal":"ignored"}}]}` + "\n\n" + finish,
			wantDelta: "Thinking",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			provider := &Provider{}
			events := make(chan llm.StreamEvent)
			go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(tt.stream)), events)

			var deltas strings.Builder
			var last llm.StreamEvent
			for event := range events {
				deltas.WriteString(event.Delta)
				last = event
			}
			assert.Equal(t, tt.wantDelta, deltas.String())
			assert.True(t, last.Done)
			require.NotNil(t, last.Usage)
			assert.Equal(t, 10, last.Usage.PromptTokens)
			if tt.wantErr == "" {
				assert.NoError(t, last.Error)
				return
			}
			require.ErrorContains(t, last.Error, tt.wantErr)
			assert.False(t, llm.ShouldRetryRequest(context.Background(), last.Error))
		})
	}
}
