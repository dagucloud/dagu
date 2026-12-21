// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/llm/llmtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Streaming requests must ask the server to include token usage in the final
// chunk, as the OpenAI provider does. Non-streaming requests must not send the
// option.
func TestBuildRequestBody_StreamOptions(t *testing.T) {
	t.Parallel()

	provider := &Provider{}
	req := &llm.ChatRequest{
		Model:    "llama3",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
	}

	tests := []struct {
		name     string
		stream   bool
		expected any
	}{
		{name: "Stream", stream: true, expected: map[string]any{"include_usage": true}},
		{name: "NoStream", stream: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := provider.buildRequestBody(req, tt.stream)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			assert.Equal(t, tt.expected, parsed["stream_options"])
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

func TestNew_TrimsTrailingSlashFromBaseURL(t *testing.T) {
	t.Parallel()

	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()

	provider, err := New(llm.Config{
		BaseURL: server.URL + "/v1/",
	})
	require.NoError(t, err)

	resp, err := provider.Chat(context.Background(), &llm.ChatRequest{
		Model:    "llama3",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, "/v1/chat/completions", gotPath)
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

// SSE allows "data:" without a following space. The chunk after the marker
// must not be emitted, which proves "data:[DONE]" ends the stream.
func TestStreamResponse_NoSpaceAfterColon(t *testing.T) {
	t.Parallel()

	stream := `data:{"choices":[{"delta":{"content":"hi"}}]}` + "\n\n" +
		"data:[DONE]\n\n" +
		`data:{"choices":[{"delta":{"content":"after done"}}]}` + "\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var got []llm.StreamEvent
	for event := range events {
		got = append(got, event)
	}

	require.Len(t, got, 2)
	assert.Equal(t, "hi", got[0].Delta)
	assert.True(t, got[1].Done)
	assert.NoError(t, got[1].Error)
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
	provider, err := New(llm.Config{BaseURL: server.Start(t)})
	require.NoError(t, err)

	req := &llm.ChatRequest{
		Model:    "llama3",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "test"}},
	}

	var records usageRecords
	_, err = provider.Chat(llm.WithUsageSink(context.Background(), &records), req)
	require.ErrorContains(t, err, "declined the request: I cannot assist with that.")
	assert.False(t, llm.ShouldRetryRequest(context.Background(), err))
	assert.Equal(t, usageRecords{{Provider: "local", Model: "llama3", Usage: llm.Usage{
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
