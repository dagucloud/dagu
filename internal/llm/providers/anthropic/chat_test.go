// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package anthropic_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolTurnContent is an assistant turn with thinking interleaved between tool
// calls, as models return it.
const toolTurnContent = `[
	{"type":"thinking","thinking":"","signature":"sig-1"},
	{"type":"tool_use","id":"tu-1","name":"lookup","input":{"q":"a"}},
	{"type":"thinking","thinking":"","signature":"sig-2"},
	{"type":"tool_use","id":"tu-2","name":"lookup","input":{"q":"b"}}
]`

// An assistant turn goes back exactly as the model produced it, which keeps
// signed thinking blocks valid in the next request of a tool loop.
func TestChatReplaysAssistantTurn(t *testing.T) {
	t.Parallel()

	server := messagesServer(
		`{"content":`+toolTurnContent+`,"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`,
		`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	)
	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	user := llm.Message{Role: llm.RoleUser, Content: "look up a and b"}
	first, err := provider.Chat(context.Background(), &llm.ChatRequest{Model: "claude-opus-5-5", Messages: []llm.Message{user}})
	require.NoError(t, err)
	require.Len(t, first.ToolCalls, 2)
	require.NotNil(t, first.ProviderState)
	assert.Equal(t, llm.ProviderAnthropic, first.ProviderState.Provider)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "claude-opus-5-5",
		Messages: []llm.Message{
			user,
			{Role: llm.RoleAssistant, ToolCalls: first.ToolCalls, ProviderState: first.ProviderState},
			{Role: llm.RoleTool, ToolCallID: "tu-1", Content: "A"},
			{Role: llm.RoleTool, ToolCallID: "tu-2", Content: "B"},
		},
	})
	require.NoError(t, err)

	requests := server.Requests()
	require.Len(t, requests, 2)
	messages := requests[1]["messages"].([]any)
	replayed, err := json.Marshal(messages[1].(map[string]any)["content"])
	require.NoError(t, err)
	assert.JSONEq(t, toolTurnContent, string(replayed))
}

// A response's prompt count includes the tokens read from and written to the
// prompt cache, which the API reports apart from input_tokens.
func TestChatCountsCachedInput(t *testing.T) {
	t.Parallel()

	server := messagesServer(`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":20,"cache_read_input_tokens":30}}`)
	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	resp, err := provider.Chat(context.Background(), &llm.ChatRequest{Model: "claude-sonnet-4-6", Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}})
	require.NoError(t, err)
	assert.Equal(t, llm.Usage{PromptTokens: 60, CompletionTokens: 5, TotalTokens: 65, CachedPromptTokens: 30, CacheWritePromptTokens: 20}, resp.Usage)
}

// A record from another provider does not replace the turn; the turn is
// rebuilt from its tool calls.
func TestChatIgnoresOtherProviderState(t *testing.T) {
	t.Parallel()

	server := messagesServer(`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "claude-sonnet-4-6",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "look up a"},
			{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID: "tu-1", Type: "function",
					Function: llm.ToolCallFunction{Name: "lookup", Arguments: `{"q":"a"}`},
				}},
				ProviderState: &llm.ProviderState{Provider: llm.ProviderGemini, Data: []byte(`[{"text":"x"}]`)},
			},
			{Role: llm.RoleTool, ToolCallID: "tu-1", Content: "A"},
		},
	})
	require.NoError(t, err)

	messages := server.Requests()[0]["messages"].([]any)
	content, err := json.Marshal(messages[1].(map[string]any)["content"])
	require.NoError(t, err)
	assert.JSONEq(t, `[{"type":"tool_use","id":"tu-1","name":"lookup","input":{"q":"a"}}]`, string(content))
}

// A rebuilt turn sends empty or null arguments as an empty object, since the
// API rejects a null input.
func TestChatSendsEmptyArgumentsAsObject(t *testing.T) {
	t.Parallel()

	server := messagesServer(`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "claude-sonnet-4-6",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "what time and date is it?"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
				{ID: "tu-1", Type: "function", Function: llm.ToolCallFunction{Name: "get_time", Arguments: ""}},
				{ID: "tu-2", Type: "function", Function: llm.ToolCallFunction{Name: "get_date", Arguments: "null"}},
			}},
			{Role: llm.RoleTool, ToolCallID: "tu-1", Content: "12:00"},
			{Role: llm.RoleTool, ToolCallID: "tu-2", Content: "2026-12-19"},
		},
	})
	require.NoError(t, err)

	messages := server.Requests()[0]["messages"].([]any)
	content, err := json.Marshal(messages[1].(map[string]any)["content"])
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"type":"tool_use","id":"tu-1","name":"get_time","input":{}},
		{"type":"tool_use","id":"tu-2","name":"get_date","input":{}}
	]`, string(content))
}

// The results of one turn's tool calls go back in a single user message, as
// the API expects for parallel tool use.
func TestChatGroupsToolResults(t *testing.T) {
	t.Parallel()

	server := messagesServer(`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "claude-sonnet-4-6",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "look up a and b"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
				{ID: "tu-1", Type: "function", Function: llm.ToolCallFunction{Name: "lookup", Arguments: `{"q":"a"}`}},
				{ID: "tu-2", Type: "function", Function: llm.ToolCallFunction{Name: "lookup", Arguments: `{"q":"b"}`}},
			}},
			{Role: llm.RoleTool, ToolCallID: "tu-1", Content: "A"},
			{Role: llm.RoleTool, ToolCallID: "tu-2", Content: "B"},
		},
	})
	require.NoError(t, err)

	messages := server.Requests()[0]["messages"].([]any)
	require.Len(t, messages, 3)
	results, err := json.Marshal(messages[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"tu-1","content":"A"},
		{"type":"tool_result","tool_use_id":"tu-2","content":"B"}
	]}`, string(results))
}

func TestChatRefusal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		body     string
		wantText string
	}{
		{
			name:     "with explanation",
			body:     `{"content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"not allowed"},"usage":{"input_tokens":10,"output_tokens":1}}`,
			wantText: "not allowed",
		},
		{
			name:     "category fallback",
			body:     `{"content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"usage":{"input_tokens":10,"output_tokens":1}}`,
			wantText: "cyber",
		},
		{
			name:     "without stop_details",
			body:     `{"content":[],"stop_reason":"refusal","usage":{"input_tokens":10,"output_tokens":1}}`,
			wantText: "no reason given",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := messagesServer(tt.body)
			provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
			require.NoError(t, err)

			var records usageRecords
			resp, err := provider.Chat(llm.WithUsageSink(context.Background(), &records), &llm.ChatRequest{
				Model:    "claude-sonnet-4-6",
				Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
			})
			require.ErrorContains(t, err, tt.wantText)
			assert.Nil(t, resp)
			assert.Equal(t, usageRecords{{
				Provider: "anthropic",
				Model:    "claude-sonnet-4-6",
				Usage:    llm.Usage{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11},
			}}, records)
		})
	}
}

func TestChatStreamRefusal(t *testing.T) {
	t.Parallel()

	sse := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"not allowed"}},"usage":{"output_tokens":1}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sse))
	}))
	t.Cleanup(ts.Close)

	provider, err := llm.NewProvider(llm.ProviderAnthropic, llm.Config{APIKey: "test-key", BaseURL: ts.URL})
	require.NoError(t, err)

	stream, err := provider.ChatStream(context.Background(), &llm.ChatRequest{
		Model:    "claude-sonnet-4-6",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}},
	})
	require.NoError(t, err)

	var last llm.StreamEvent
	for ev := range stream {
		last = ev
	}
	assert.True(t, last.Done)
	assert.Equal(t, "refusal", last.FinishReason)
	require.ErrorContains(t, last.Error, "not allowed")
	require.NotNil(t, last.Usage)
	assert.Equal(t, llm.Usage{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11}, *last.Usage)
}
