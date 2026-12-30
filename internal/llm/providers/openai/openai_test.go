// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package openai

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

// A single SSE data line larger than bufio.Scanner's default 64 KiB limit must
// not terminate the stream.
func TestStreamResponse_LargeEvent(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("a", 200*1024)
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"" + big + "\"}}]}\n\n" +
		"data: [DONE]\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var deltas []string
	done := false
	for event := range events {
		require.NoError(t, event.Error)
		if event.Done {
			done = true
			continue
		}
		deltas = append(deltas, event.Delta)
	}
	require.True(t, done)
	require.Equal(t, []string{big}, deltas)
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

// Reasoning effort is sent as the Chat Completions reasoning_effort string and
// passes through, except that an unset effort is medium and max becomes xhigh.
func TestBuildRequestBody_ReasoningEffort(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	tests := []struct {
		name     string
		thinking *llm.ThinkingRequest
		expected any
	}{
		{name: "Disabled", thinking: &llm.ThinkingRequest{Effort: llm.ThinkingEffortHigh}},
		{name: "Unset", thinking: &llm.ThinkingRequest{Enabled: true}, expected: "medium"},
		{name: "None", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortNone}, expected: "none"},
		{name: "Minimal", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMinimal}, expected: "minimal"},
		{name: "XHigh", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortXHigh}, expected: "xhigh"},
		{name: "Max", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMax}, expected: "xhigh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := &llm.ChatRequest{
				Model:    "gpt-5.5",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				Thinking: tt.thinking,
			}
			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			assert.Equal(t, tt.expected, parsed["reasoning_effort"])
			assert.NotContains(t, parsed, "reasoning")
		})
	}
}

func TestBuildRequestBody_MaxTokensParameter(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	tests := []struct {
		model      string
		completion bool
	}{
		{"gpt-5", true},
		{"gpt-5.4-mini", true},
		{"o3-mini", true},
		{"gpt-4o", false},
		{"gpt-oss-20b", false},
		{"my-deployment", false},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			t.Parallel()
			maxTokens := 100
			req := &llm.ChatRequest{
				Model:     tt.model,
				Messages:  []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				MaxTokens: &maxTokens,
			}
			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			if tt.completion {
				assert.Equal(t, float64(100), parsed["max_completion_tokens"])
				assert.NotContains(t, parsed, "max_tokens")
			} else {
				assert.Equal(t, float64(100), parsed["max_tokens"])
				assert.NotContains(t, parsed, "max_completion_tokens")
			}
		})
	}
}

func TestBuildRequestBody_SamplingParameters(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	tests := []struct {
		name     string
		model    string
		thinking *llm.ThinkingRequest
		included bool
	}{
		{name: "gpt-5", model: "gpt-5", included: false},
		{name: "gpt-5 dated", model: "gpt-5-2025-08-07", included: false},
		{name: "gpt-5-mini", model: "gpt-5-mini", included: false},
		{name: "gpt-5-nano dated", model: "gpt-5-nano-2025-08-07", included: false},
		{name: "gpt-5-chat-latest", model: "gpt-5-chat-latest", included: true},
		{name: "gpt-5.1", model: "gpt-5.1", included: true},
		{name: "gpt-5.2", model: "gpt-5.2", included: true},
		{name: "gpt-5.4", model: "gpt-5.4", included: true},
		{name: "gpt-5.4-mini", model: "gpt-5.4-mini", included: true},
		{name: "gpt-5.4-mini thinking", model: "gpt-5.4-mini", thinking: &llm.ThinkingRequest{Enabled: true}, included: false},
		{name: "gpt-5.5", model: "gpt-5.5", included: false},
		{name: "gpt-5.5 dated", model: "gpt-5.5-2026-04-23", included: false},
		{name: "gpt-5.6", model: "gpt-5.6", included: false},
		{name: "gpt-5.6-terra", model: "gpt-5.6-terra", included: false},
		{name: "gpt-6-luna", model: "gpt-6-luna", included: false},
		{name: "gpt-6.2-sol", model: "gpt-6.2-sol", included: false},
		{name: "o1", model: "o1", included: false},
		{name: "o3-mini", model: "o3-mini", included: false},
		{name: "gpt-4o", model: "gpt-4o", included: true},
		{name: "gpt-4o thinking", model: "gpt-4o", thinking: &llm.ThinkingRequest{Enabled: true}, included: false},
		{name: "gpt-oss-20b", model: "gpt-oss-20b", included: true},
		{name: "my-deployment", model: "my-deployment", included: true},
		{name: "gpt-6.2-luna", model: "gpt-6.2-luna", included: true},
		{name: "gpt-6-fallback", model: "gpt-6-fallback", included: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			temp := 0.7
			topP := 0.9
			req := &llm.ChatRequest{
				Model:       tt.model,
				Messages:    []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				Temperature: &temp,
				TopP:        &topP,
				Thinking:    tt.thinking,
			}
			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			if tt.included {
				assert.Equal(t, temp, parsed["temperature"])
				assert.Equal(t, topP, parsed["top_p"])
			} else {
				assert.NotContains(t, parsed, "temperature")
				assert.NotContains(t, parsed, "top_p")
			}
		})
	}
}

func TestStreamResponse_PreservesFinishReason(t *testing.T) {
	t.Parallel()

	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\"},\"finish_reason\":\"length\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":32,\"total_tokens\":42}}\n\n" +
		"data: [DONE]\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var doneEvent *llm.StreamEvent
	for event := range events {
		require.NoError(t, event.Error)
		if event.Done {
			e := event
			doneEvent = &e
		}
	}
	require.NotNil(t, doneEvent)
	assert.Equal(t, "length", doneEvent.FinishReason)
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
			`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"I cannot assist with that."},"finish_reason":"stop"}],"usage":{"prompt_tokens":500,"completion_tokens":20,"total_tokens":520}}`,
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"Allowed response","refusal":"ignored"},"finish_reason":"stop"}]}`,
		},
	}
	provider, err := llm.NewProvider(llm.ProviderOpenAI, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	req := &llm.ChatRequest{
		Model:    "gpt-4o",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}},
	}

	var records usageRecords
	_, err = provider.Chat(llm.WithUsageSink(context.Background(), &records), req)
	require.ErrorContains(t, err, "declined the request: I cannot assist with that.")
	assert.False(t, llm.ShouldRetryRequest(context.Background(), err))
	assert.Equal(t, usageRecords{{
		Provider: "openai",
		Model:    "gpt-4o",
		Usage:    llm.Usage{PromptTokens: 500, CompletionTokens: 20, TotalTokens: 520},
	}}, records)

	resp, err := provider.Chat(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "Allowed response", resp.Content)
}

func TestStreamResponse_Refusal(t *testing.T) {
	t.Parallel()

	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":null,\"refusal\":\"I cannot \"}}]}\n\n" +
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"assist with that.\"}}]}\n\n" +
		"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":500,\"completion_tokens\":20,\"total_tokens\":520}}\n\n" +
		"data: [DONE]\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var deltas strings.Builder
	var last llm.StreamEvent
	for event := range events {
		deltas.WriteString(event.Delta)
		last = event
	}
	assert.Empty(t, deltas.String())
	assert.True(t, last.Done)
	assert.Equal(t, "stop", last.FinishReason)
	require.ErrorContains(t, last.Error, "declined the request: I cannot assist with that.")
	assert.False(t, llm.ShouldRetryRequest(context.Background(), last.Error))
	require.NotNil(t, last.Usage)
	assert.Equal(t, llm.Usage{PromptTokens: 500, CompletionTokens: 20, TotalTokens: 520}, *last.Usage)
}

// A refused stream still reports its billed usage once to the context's sink.
func TestChatStream_Refusal(t *testing.T) {
	t.Parallel()

	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":null,\"refusal\":\"I cannot \"}}]}\n\n" +
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"assist with that.\"}}]}\n\n" +
		"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":500,\"completion_tokens\":20,\"total_tokens\":520}}\n\n" +
		"data: [DONE]\n\n"

	server := &llmtest.Server{
		Path:      defaultChatEndpoint,
		Responses: []string{stream},
	}
	provider, err := llm.NewProvider(llm.ProviderOpenAI, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	var records usageRecords
	events, err := provider.ChatStream(llm.WithUsageSink(context.Background(), &records), &llm.ChatRequest{
		Model:    "gpt-4o",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}},
	})
	require.NoError(t, err)

	var last llm.StreamEvent
	for event := range events {
		last = event
	}
	assert.True(t, last.Done)
	assert.Equal(t, "stop", last.FinishReason)
	require.ErrorContains(t, last.Error, "declined the request: I cannot assist with that.")
	assert.Equal(t, usageRecords{{
		Provider: "openai",
		Model:    "gpt-4o",
		Usage:    llm.Usage{PromptTokens: 500, CompletionTokens: 20, TotalTokens: 520},
	}}, records)
}
