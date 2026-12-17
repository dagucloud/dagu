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
