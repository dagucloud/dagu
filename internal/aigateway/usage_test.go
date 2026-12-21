// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/llm"
)

// meteredAnswer is the usage that the relay read of one answer.
type meteredAnswer struct {
	model string
	usage llm.Usage
}

// The relay reads the usage that an answer of each protocol reports, whole
// or streamed, also across chunks that split a line. An answer that reports
// none, a failed answer, and an answer to a request that asks the model for
// no answer meter nothing.
func TestRelayMetersUsage(t *testing.T) {
	t.Parallel()
	const (
		messages  = connection.ProtocolAnthropicMessages
		chat      = connection.ProtocolOpenAIChat
		responses = connection.ProtocolOpenAIResponses
		gemini    = connection.ProtocolGeminiGenerateContent
		json      = "application/json"
		sse       = "text/event-stream"
	)
	for name, tc := range map[string]struct {
		protocol    connection.Protocol
		path        string
		status      int
		contentType string
		// chunks are written one by one, so a line can span two.
		chunks []string
		want   []meteredAnswer
	}{
		"messages": {
			protocol: messages, path: "/v1/messages", contentType: json,
			chunks: []string{`{"model":"claude-sonnet-5-5","content":[],"usage":{"input_tokens":10,` +
				`"cache_read_input_tokens":80,"cache_creation_input_tokens":5,"output_tokens":20}}`},
			want: []meteredAnswer{{"claude-sonnet-5-5", llm.Usage{
				PromptTokens: 95, CompletionTokens: 20, TotalTokens: 115, CachedPromptTokens: 80, CacheWritePromptTokens: 5,
			}}},
		},
		"messages stream": {
			protocol: messages, path: "/v1/messages", contentType: sse,
			chunks: []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-4-5\",",
				"\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":80,\"output_tokens\":1}}}\n\n" +
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n" +
					"event: message_delta\r\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":20}}\r\n\r\n",
			},
			want: []meteredAnswer{{"claude-haiku-4-5", llm.Usage{
				PromptTokens: 90, CompletionTokens: 20, TotalTokens: 110, CachedPromptTokens: 80,
			}}},
		},
		"chat stream": {
			protocol: chat, path: "/chat/completions", contentType: sse,
			chunks: []string{
				"data: {\"model\":\"gpt-5\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n",
				"data: {\"model\":\"gpt-5\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":30," +
					"\"total_tokens\":130,\"prompt_tokens_details\":{\"cached_tokens\":40}," +
					"\"completion_tokens_details\":{\"reasoning_tokens\":10}}}\n\ndata: [DONE]\n\n",
			},
			want: []meteredAnswer{{"gpt-5", llm.Usage{
				PromptTokens: 100, CompletionTokens: 30, TotalTokens: 130, CachedPromptTokens: 40, ReasoningTokens: 10,
			}}},
		},
		"responses stream": {
			protocol: responses, path: "/responses", contentType: sse,
			chunks: []string{
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-5\",\"usage\":null}}\n\n",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5-2025-08-07\"," +
					"\"usage\":{\"input_tokens\":50,\"output_tokens\":7,\"total_tokens\":57," +
					"\"input_tokens_details\":{\"cached_tokens\":20},\"output_tokens_details\":{\"reasoning_tokens\":3}}}}\n\n",
			},
			want: []meteredAnswer{{"gpt-5-2025-08-07", llm.Usage{
				PromptTokens: 50, CompletionTokens: 7, TotalTokens: 57, CachedPromptTokens: 20, ReasoningTokens: 3,
			}}},
		},
		"gemini stream": {
			protocol: gemini, path: "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", contentType: sse,
			chunks: []string{
				"data: {\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":12,\"totalTokenCount\":12},\"modelVersion\":\"gemini-2.5-pro\"}\r\n\r\n",
				"data: {\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":4," +
					"\"thoughtsTokenCount\":6,\"cachedContentTokenCount\":2,\"totalTokenCount\":22},\"modelVersion\":\"gemini-2.5-pro\"}\r\n\r\n",
			},
			want: []meteredAnswer{{"gemini-2.5-pro", llm.Usage{
				PromptTokens: 12, CompletionTokens: 10, TotalTokens: 22, CachedPromptTokens: 2, ReasoningTokens: 6,
			}}},
		},
		"gemini array stream": {
			protocol: gemini, path: "/v1beta/models/gemini-2.5-flash:streamGenerateContent", contentType: json,
			chunks: []string{
				`[{"candidates":[],"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}},`,
				`{"candidates":[],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8},"modelVersion":"gemini-2.5-flash"}]`,
			},
			want: []meteredAnswer{{"gemini-2.5-flash", llm.Usage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8}}},
		},
		"no usage": {
			protocol: messages, path: "/v1/messages", contentType: json,
			chunks: []string{`{"model":"claude-sonnet-5-5","content":[]}`},
		},
		"failed answer": {
			protocol: messages, path: "/v1/messages", status: http.StatusTooManyRequests, contentType: json,
			chunks: []string{`{"model":"claude-sonnet-5-5","usage":{"input_tokens":10}}`},
		},
		"count tokens": {
			protocol: messages, path: "/v1/messages/count_tokens", contentType: json,
			chunks: []string{`{"input_tokens":10,"usage":{"input_tokens":10}}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gateway := &fakeDoer{handler: func(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
				_, _ = io.Copy(io.Discard, req.Body)
				_ = sink.Head(ctx, max(tc.status, http.StatusOK), http.Header{"Content-Type": {tc.contentType}})
				for _, chunk := range tc.chunks {
					if err := sink.Write(ctx, []byte(chunk)); err != nil {
						return "", aigateway.Fail(aigateway.ReasonCanceled, "gone")
					}
				}
				return "", nil
			}}
			var mu sync.Mutex
			var metered []meteredAnswer
			relay, err := aigateway.StartRelay(context.Background(), tc.protocol, func() aigateway.RelayTransport {
				return aigateway.NewTransport(gateway, aigateway.Subject{RunID: "run-1", DAGName: "fix-bug", StepName: "code"}, relayConnection, tc.protocol, nil)
			}, nil, nil, func(model string, usage llm.Usage) {
				mu.Lock()
				defer mu.Unlock()
				metered = append(metered, meteredAnswer{model, usage})
			})
			require.NoError(t, err)

			resp := do(t, relay, http.MethodPost, tc.path, `{"model":"m"}`, withSecret(relay))
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			// Close returns once every request has ended, its usage read.
			require.NoError(t, relay.Close())
			assert.Equal(t, tc.want, metered)
		})
	}
}
