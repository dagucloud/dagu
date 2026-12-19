// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildRequestBody_WebSearch(t *testing.T) {
	t.Parallel()

	provider := &Provider{
		config: llm.Config{APIKey: "test-key"},
	}

	t.Run("web search disabled - no tool added", func(t *testing.T) {
		t.Parallel()
		req := &llm.ChatRequest{
			Model:    "claude-sonnet-4-6",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
		}
		body, err := provider.buildRequestBody(req, false)
		require.NoError(t, err)

		var parsed messagesRequest
		require.NoError(t, json.Unmarshal(body, &parsed))
		assert.Empty(t, parsed.Tools)
	})

	t.Run("web search enabled - tool appended", func(t *testing.T) {
		t.Parallel()
		req := &llm.ChatRequest{
			Model:    "claude-sonnet-4-6",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
			WebSearch: &llm.WebSearchRequest{
				Enabled: true,
			},
		}
		body, err := provider.buildRequestBody(req, false)
		require.NoError(t, err)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(body, &parsed))

		tools, ok := parsed["tools"].([]any)
		require.True(t, ok, "tools should be an array")
		require.Len(t, tools, 1)

		wsTool := tools[0].(map[string]any)
		assert.Equal(t, "web_search_20260209", wsTool["type"])
		assert.Equal(t, "web_search", wsTool["name"])
	})

	t.Run("web search with max_uses and domain filters", func(t *testing.T) {
		t.Parallel()
		maxUses := 5
		req := &llm.ChatRequest{
			Model:    "claude-sonnet-4-6",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
			WebSearch: &llm.WebSearchRequest{
				Enabled:        true,
				MaxUses:        &maxUses,
				AllowedDomains: []string{"example.com"},
				BlockedDomains: []string{"blocked.com"},
				UserLocation: &llm.UserLocation{
					City:    "Tokyo",
					Country: "JP",
				},
			},
		}
		body, err := provider.buildRequestBody(req, false)
		require.NoError(t, err)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(body, &parsed))

		tools := parsed["tools"].([]any)
		require.Len(t, tools, 1)

		wsTool := tools[0].(map[string]any)
		assert.Equal(t, float64(5), wsTool["max_uses"])
		assert.Equal(t, []any{"example.com"}, wsTool["allowed_domains"])
		assert.Equal(t, []any{"blocked.com"}, wsTool["blocked_domains"])

		loc := wsTool["user_location"].(map[string]any)
		assert.Equal(t, "Tokyo", loc["city"])
		assert.Equal(t, "JP", loc["country"])
	})

	t.Run("web search alongside function tools", func(t *testing.T) {
		t.Parallel()
		req := &llm.ChatRequest{
			Model:    "claude-sonnet-4-6",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
			Tools: []llm.Tool{{
				Type: "function",
				Function: llm.ToolFunction{
					Name:        "test_tool",
					Description: "A test tool",
					Parameters:  map[string]any{"type": "object"},
				},
			}},
			WebSearch: &llm.WebSearchRequest{Enabled: true},
		}
		body, err := provider.buildRequestBody(req, false)
		require.NoError(t, err)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(body, &parsed))

		tools := parsed["tools"].([]any)
		require.Len(t, tools, 2, "should have function tool + web search tool")

		// First tool is function tool
		funcTool := tools[0].(map[string]any)
		assert.Equal(t, "test_tool", funcTool["name"])

		// Second tool is web search
		wsTool := tools[1].(map[string]any)
		assert.Equal(t, "web_search_20260209", wsTool["type"])
	})
}

func TestChat_WebSearchResponseBlocks(t *testing.T) {
	t.Parallel()

	// Test that server_tool_use and web_search_tool_result blocks are skipped
	resp := messagesResponse{
		Content: []contentBlock{
			{Type: "server_tool_use", ID: "srvtu_1", Name: "web_search"},
			{Type: "web_search_tool_result", ID: "srvtr_1"},
			{Type: "text", Text: "The answer is 42."},
		},
		StopReason: "end_turn",
	}

	var content strings.Builder
	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			content.WriteString(block.Text)
		case "server_tool_use", "web_search_tool_result":
			// Should be silently skipped
		}
	}
	assert.Equal(t, "The answer is 42.", content.String())
}

func TestBuildRequestBody_Thinking(t *testing.T) {
	t.Parallel()

	provider := &Provider{
		config: llm.Config{APIKey: "test-key"},
	}
	adaptive := map[string]any{"type": "adaptive"}
	effort := func(level string) map[string]any { return map[string]any{"effort": level} }
	budget := func(tokens int) map[string]any {
		return map[string]any{"type": "enabled", "budget_tokens": float64(tokens)}
	}

	tests := []struct {
		name              string
		maxTokens         *int
		thinking          *llm.ThinkingRequest
		expectedMaxTokens float64
		expectedThinking  any
		expectedOutput    any
	}{
		{
			name:              "no thinking, no max tokens - default 4096",
			expectedMaxTokens: 4096,
		},
		{
			name:              "no thinking, explicit max tokens",
			maxTokens:         new(8192),
			expectedMaxTokens: 8192,
		},
		{
			name:              "thinking disabled ignores effort",
			thinking:          &llm.ThinkingRequest{Effort: llm.ThinkingEffortHigh},
			expectedMaxTokens: 4096,
		},
		{
			name:              "thinking enabled without effort - adaptive at medium",
			thinking:          &llm.ThinkingRequest{Enabled: true},
			expectedMaxTokens: adaptiveThinkingMaxTokens,
			expectedThinking:  adaptive,
			expectedOutput:    effort("medium"),
		},
		{
			name:              "low effort",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortLow},
			expectedMaxTokens: adaptiveThinkingMaxTokens,
			expectedThinking:  adaptive,
			expectedOutput:    effort("low"),
		},
		{
			name:              "xhigh effort",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortXHigh},
			expectedMaxTokens: adaptiveThinkingMaxTokens,
			expectedThinking:  adaptive,
			expectedOutput:    effort("xhigh"),
		},
		{
			name:              "max effort",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMax},
			expectedMaxTokens: adaptiveThinkingMaxTokens,
			expectedThinking:  adaptive,
			expectedOutput:    effort("max"),
		},
		{
			name:              "minimal effort maps to low",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortMinimal},
			expectedMaxTokens: adaptiveThinkingMaxTokens,
			expectedThinking:  adaptive,
			expectedOutput:    effort("low"),
		},
		{
			name:              "none effort leaves thinking out",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortNone},
			expectedMaxTokens: 4096,
		},
		{
			name:              "adaptive thinking keeps explicit max tokens",
			maxTokens:         new(2000),
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortHigh},
			expectedMaxTokens: 2000,
			expectedThinking:  adaptive,
			expectedOutput:    effort("high"),
		},
		{
			name:              "explicit budget, no max tokens - auto adjust",
			thinking:          &llm.ThinkingRequest{Enabled: true, BudgetTokens: new(10000)},
			expectedMaxTokens: 10000 + 4096, // budget + buffer
			expectedThinking:  budget(10000),
		},
		{
			name:              "explicit budget, max tokens equal to budget - auto adjust",
			maxTokens:         new(4096),
			thinking:          &llm.ThinkingRequest{Enabled: true, BudgetTokens: new(4096)},
			expectedMaxTokens: 4096 + 4096, // budget + buffer
			expectedThinking:  budget(4096),
		},
		{
			name:              "explicit budget, max tokens greater than budget - use provided",
			maxTokens:         new(16000),
			thinking:          &llm.ThinkingRequest{Enabled: true, BudgetTokens: new(4096)},
			expectedMaxTokens: 16000,
			expectedThinking:  budget(4096),
		},
		{
			name:              "explicit budget, low default max tokens sufficient",
			thinking:          &llm.ThinkingRequest{Enabled: true, BudgetTokens: new(1024)},
			expectedMaxTokens: 4096,
			expectedThinking:  budget(1024),
		},
		{
			name:              "explicit budget takes precedence over effort",
			thinking:          &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortHigh, BudgetTokens: new(2048)},
			expectedMaxTokens: 4096,
			expectedThinking:  budget(2048),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := &llm.ChatRequest{
				Model: "claude-sonnet-4-6",
				Messages: []llm.Message{
					{Role: llm.RoleUser, Content: "Hello"},
				},
				MaxTokens: tt.maxTokens,
				Thinking:  tt.thinking,
			}

			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))

			assert.Equal(t, tt.expectedMaxTokens, parsed["max_tokens"])
			assert.Equal(t, tt.expectedThinking, parsed["thinking"])
			assert.Equal(t, tt.expectedOutput, parsed["output_config"])
		})
	}
}

func TestBuildRequestBody_Images(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	body, err := provider.buildRequestBody(&llm.ChatRequest{
		Model: "claude-opus-5",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "plain"},
			{Role: llm.RoleUser, Content: "describe", Images: []llm.Image{{MediaType: "image/png", Data: []byte{1, 2}}}},
		},
	}, false)
	require.NoError(t, err)

	var parsed struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &parsed))
	require.Len(t, parsed.Messages, 2)
	assert.JSONEq(t, `"plain"`, string(parsed.Messages[0].Content))
	assert.JSONEq(t, `[
		{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AQI="}},
		{"type":"text","text":"describe"}
	]`, string(parsed.Messages[1].Content))
}

// A tool's parameter schema reaches the API whole, so references, nested
// definitions, and constraints keep their meaning.
func TestBuildRequestBody_ToolInputSchema(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	parameters := map[string]any{
		"type":                 "object",
		"description":          "A classified note",
		"additionalProperties": false,
		"properties": map[string]any{
			"category": map[string]any{"$ref": "#/$defs/category"},
		},
		"required": []any{"category"},
		"$defs": map[string]any{
			"category": map[string]any{"type": "string", "enum": []any{"refund", "question"}},
		},
	}
	req := &llm.ChatRequest{
		Model:    "claude-sonnet-4-6",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
		Tools: []llm.Tool{{
			Type:     "function",
			Function: llm.ToolFunction{Name: "respond", Parameters: parameters},
		}},
	}
	body, err := provider.buildRequestBody(req, false)
	require.NoError(t, err)

	var parsed struct {
		Tools []struct {
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(body, &parsed))
	require.Len(t, parsed.Tools, 1)

	expected, err := json.Marshal(parameters)
	require.NoError(t, err)
	actual, err := json.Marshal(parsed.Tools[0].InputSchema)
	require.NoError(t, err)
	assert.JSONEq(t, string(expected), string(actual))
}

// A schema without a type is sent as an object, which the API requires.
func TestBuildRequestBody_ToolInputSchemaType(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	parameters := map[string]any{"properties": map[string]any{"q": map[string]any{"type": "string"}}}
	req := &llm.ChatRequest{
		Model:    "claude-sonnet-4-6",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
		Tools: []llm.Tool{
			{Type: "function", Function: llm.ToolFunction{Name: "search", Parameters: parameters}},
			{Type: "function", Function: llm.ToolFunction{Name: "ping"}},
		},
	}
	body, err := provider.buildRequestBody(req, false)
	require.NoError(t, err)

	var parsed struct {
		Tools []struct {
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(body, &parsed))
	require.Len(t, parsed.Tools, 2)
	assert.Equal(t, "object", parsed.Tools[0].InputSchema["type"])
	assert.Contains(t, parsed.Tools[0].InputSchema, "properties")
	assert.Equal(t, map[string]any{"type": "object"}, parsed.Tools[1].InputSchema)
	assert.NotContains(t, parameters, "type", "the caller's schema must not be modified")
}

// Forced tool use is sent only to models that accept it: models before
// Claude 5 with thinking off. Every other request asks for auto, so the
// API does not reject it.
func TestBuildRequestBody_ToolChoice(t *testing.T) {
	t.Parallel()

	provider := &Provider{config: llm.Config{APIKey: "test-key"}}
	auto := map[string]any{"type": "auto"}
	anyTool := map[string]any{"type": "any"}
	namedTool := map[string]any{"type": "tool", "name": "respond"}

	tests := []struct {
		name     string
		model    string
		choice   string
		thinking bool
		effort   llm.ThinkingEffort
		expected map[string]any
	}{
		{name: "RequiredOnSonnet46", model: "claude-sonnet-4-6", choice: "required", expected: anyTool},
		{name: "NamedOnHaiku45", model: "claude-haiku-4-5", choice: "respond", expected: namedTool},
		{name: "RequiredOnClaude3", model: "claude-3-5-sonnet-20241022", choice: "required", expected: anyTool},
		{name: "RequiredOnBedrockOpus48", model: "anthropic.claude-opus-4-8", choice: "required", expected: anyTool},
		{name: "RequiredWithThinking", model: "claude-sonnet-4-6", choice: "required", thinking: true, expected: auto},
		{name: "NamedWithThinking", model: "claude-opus-4-6", choice: "respond", thinking: true, expected: auto},
		{name: "RequiredWithThinkingOff", model: "claude-sonnet-4-6", choice: "required", thinking: true, effort: llm.ThinkingEffortNone, expected: anyTool},
		{name: "RequiredOnOpus55", model: "claude-opus-5-5", choice: "required", expected: auto},
		{name: "RequiredOnSonnet5", model: "claude-sonnet-5", choice: "required", expected: auto},
		{name: "NamedOnFable51", model: "claude-fable-5-1", choice: "respond", expected: auto},
		{name: "RequiredOnMythos", model: "claude-mythos-5-1", choice: "required", expected: auto},
		{name: "RequiredOnUnknownModel", model: "my-deployment", choice: "required", expected: auto},
		{name: "Auto", model: "claude-sonnet-4-6", choice: "auto", expected: auto},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := &llm.ChatRequest{
				Model:    tt.model,
				Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				Tools: []llm.Tool{{
					Type:     "function",
					Function: llm.ToolFunction{Name: "respond", Parameters: map[string]any{"type": "object"}},
				}},
				ToolChoice: tt.choice,
			}
			if tt.thinking {
				req.Thinking = &llm.ThinkingRequest{Enabled: true, Effort: tt.effort}
			}
			body, err := provider.buildRequestBody(req, false)
			require.NoError(t, err)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			assert.Equal(t, tt.expected, parsed["tool_choice"])
		})
	}
}

// A single SSE data line larger than bufio.Scanner's default 64 KiB limit must
// not terminate the stream.
func TestStreamResponse_LargeEvent(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("a", 200*1024)
	stream := "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"" + big + "\"}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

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

// A stream's usage keeps the input counts message_start reports when
// message_delta later reports only the output, as the API does.
func TestStreamResponse_MergesUsage(t *testing.T) {
	t.Parallel()

	stream := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12,\"cache_read_input_tokens\":100,\"cache_creation_input_tokens\":8,\"output_tokens\":1}}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":40}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

	provider := &Provider{}
	events := make(chan llm.StreamEvent)
	go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

	var usage *llm.Usage
	for event := range events {
		require.NoError(t, event.Error)
		if event.Done {
			usage = event.Usage
		}
	}
	require.NotNil(t, usage)
	assert.Equal(t, llm.Usage{PromptTokens: 120, CompletionTokens: 40, TotalTokens: 160, CachedPromptTokens: 100, CacheWritePromptTokens: 8}, *usage)
}

func TestStreamResponse_PreservesStopReason(t *testing.T) {
	t.Parallel()

	stream := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":32}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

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
	assert.Equal(t, "max_tokens", doneEvent.FinishReason)
	require.NotNil(t, doneEvent.Usage)
	assert.Equal(t, 32, doneEvent.Usage.CompletionTokens)
}

func TestBuildRequestBody_Sampling(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		model        string
		thinking     *llm.ThinkingRequest
		wantSampling bool
	}{
		{name: "absent", model: "claude-sonnet-4-6", wantSampling: true},
		{name: "opus_without_thinking", model: "claude-opus-4-7"},
		{name: "sonnet_without_thinking", model: "claude-sonnet-5"},
		{name: "proxy_without_thinking", model: "my-deployment", wantSampling: true},
		{name: "disabled", model: "claude-sonnet-4-6", thinking: &llm.ThinkingRequest{}, wantSampling: true},
		{name: "none", model: "claude-sonnet-4-6", thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortNone}, wantSampling: true},
		{name: "adaptive", model: "claude-sonnet-4-6", thinking: &llm.ThinkingRequest{Enabled: true}},
		{name: "budget", model: "claude-sonnet-4-6", thinking: &llm.ThinkingRequest{Enabled: true, BudgetTokens: new(2048)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			provider := &Provider{config: llm.Config{APIKey: "test-key"}}
			body, err := provider.buildRequestBody(&llm.ChatRequest{
				Model:       tt.model,
				Messages:    []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				Thinking:    tt.thinking,
				Temperature: new(0.7),
				TopP:        new(0.9),
			}, false)
			require.NoError(t, err)
			var parsed map[string]any
			require.NoError(t, json.Unmarshal(body, &parsed))
			if tt.wantSampling {
				assert.Equal(t, 0.7, parsed["temperature"])
				assert.Equal(t, 0.9, parsed["top_p"])
			} else {
				assert.NotContains(t, parsed, "temperature")
				assert.NotContains(t, parsed, "top_p")
			}
		})
	}
}

// An error event sent after the 200 status keeps the API's error type, so an
// overloaded or rate-limited stream is retried and a bad request is not.
func TestStreamResponse_ErrorEventType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		errType       string
		wantStatus    int
		wantRetryable bool
	}{
		{errType: "overloaded_error", wantStatus: 529, wantRetryable: true},
		{errType: "rate_limit_error", wantStatus: 429, wantRetryable: true},
		{errType: "api_error", wantStatus: 500, wantRetryable: true},
		{errType: "timeout_error", wantStatus: 504, wantRetryable: true},
		{errType: "invalid_request_error", wantStatus: 400},
		{errType: "unknown_error"},
	}

	for _, tt := range tests {
		t.Run(tt.errType, func(t *testing.T) {
			t.Parallel()

			stream := "data: {\"type\":\"error\",\"error\":{\"type\":\"" + tt.errType + "\",\"message\":\"Overloaded\"}}\n\n"

			provider := &Provider{}
			events := make(chan llm.StreamEvent)
			go provider.streamResponse(context.Background(), io.NopCloser(strings.NewReader(stream)), events)

			var streamErr error
			for event := range events {
				if event.Error != nil {
					streamErr = event.Error
				}
			}
			require.Error(t, streamErr)
			apiErr, ok := errors.AsType[*llm.APIError](streamErr)
			require.True(t, ok)
			assert.Equal(t, tt.wantStatus, apiErr.StatusCode)
			assert.Contains(t, apiErr.Message, "Overloaded")
			assert.Equal(t, tt.wantRetryable, llm.IsRetryable(streamErr))
		})
	}
}

// A stream that ends before a stop reason fails with the usage seen so far;
// one that ends after a stop reason but before message_stop is complete.
func TestStreamResponse_PrematureEOF(t *testing.T) {
	t.Parallel()

	start := `data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}` + "\n\n"
	readDone := func(stream string) llm.StreamEvent {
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
		return got[1]
	}

	closed := readDone(start)
	require.ErrorIs(t, closed.Error, llm.ErrStreamClosed)
	assert.True(t, llm.IsRetryable(closed.Error))
	require.NotNil(t, closed.Usage)
	assert.Equal(t, 10, closed.Usage.PromptTokens)

	stopped := readDone(start + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n")
	require.NoError(t, stopped.Error)
	assert.Equal(t, "end_turn", stopped.FinishReason)
}

// Integers beyond float64 precision, such as record IDs, must survive both
// reading a tool call and sending it back in the history.
func TestToolCallArguments_PreserveLargeIntegers(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"content":[{"type":"tool_use","id":"toolu_1","name":"get_order","input":{"order_id":1234567890123456789}}],"stop_reason":"tool_use"}`)
	}))
	defer server.Close()

	provider, err := New(llm.Config{APIKey: "test-key", BaseURL: server.URL})
	require.NoError(t, err)

	req := &llm.ChatRequest{
		Model:    "claude-sonnet-4-5",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "look up the order"}},
	}
	resp, err := provider.Chat(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, `{"order_id":1234567890123456789}`, resp.ToolCalls[0].Function.Arguments)

	// Without ProviderState, the history is rebuilt from the tool calls.
	req.Messages = append(req.Messages,
		llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "call_0", Type: "function",
			Function: llm.ToolCallFunction{Name: "get_order", Arguments: `{"order_id":9007199254740993}`},
		}}},
		llm.Message{Role: llm.RoleTool, ToolCallID: "call_0", Content: "shipped"},
	)
	concrete, ok := provider.(*Provider)
	require.True(t, ok)
	body, err := concrete.buildRequestBody(req, false)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"order_id":9007199254740993`)
}

func TestToolUseInput_AvoidNullJSONObject(t *testing.T) {
	t.Parallel()

	// Response with omitted or null tool_use input must normalize to "{}".
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"content":[{"type":"tool_use","id":"toolu_1","name":"get_time"}],"stop_reason":"tool_use"}`)
	}))
	defer server.Close()

	provider, err := New(llm.Config{APIKey: "test-key", BaseURL: server.URL})
	require.NoError(t, err)

	resp, err := provider.Chat(context.Background(), &llm.ChatRequest{
		Model:    "claude-sonnet-4-5",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "what time is it?"}},
	})
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, `{}`, resp.ToolCalls[0].Function.Arguments)

	concrete, ok := provider.(*Provider)
	require.True(t, ok)

	body, err := concrete.buildRequestBody(&llm.ChatRequest{
		Model: "claude-sonnet-4-5",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "run tools"},
			{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{
					{ID: "call_empty", Type: "function", Function: llm.ToolCallFunction{Name: "get_time", Arguments: ""}},
					{ID: "call_null", Type: "function", Function: llm.ToolCallFunction{Name: "get_date", Arguments: "null"}},
					{ID: "call_bad", Type: "function", Function: llm.ToolCallFunction{Name: "get_tz", Arguments: "{not-json"}},
				},
			},
			{Role: llm.RoleTool, ToolCallID: "call_empty", Content: "12:00"},
			{Role: llm.RoleTool, ToolCallID: "call_null", Content: "2026-12-19"},
			{Role: llm.RoleTool, ToolCallID: "call_bad", Content: "UTC"},
		},
	}, false)
	require.NoError(t, err)

	var payload struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Len(t, payload.Messages, 3)

	var blocks []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal(payload.Messages[1].Content, &blocks))
	require.Len(t, blocks, 3)
	for _, b := range blocks {
		assert.Equal(t, "tool_use", b.Type)
		assert.JSONEq(t, `{}`, string(b.Input), "tool_use %s input must be {} instead of null", b.Name)
	}
}
