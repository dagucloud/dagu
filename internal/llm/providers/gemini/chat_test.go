// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gemini_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/llm/llmtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestThinkingRequests(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		model string
		want  string
	}{
		{model: "gemini-2.5-flash", want: `{"thinkingBudget":8192}`},
		{model: "gemini-3.8-flash", want: `{"thinkingLevel":"HIGH"}`},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(tt.model+"/stream="+strconv.FormatBool(stream), func(t *testing.T) {
				var requestBody []byte
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					wantPath := "/models/" + tt.model
					if stream {
						wantPath += ":streamGenerateContent"
					} else {
						wantPath += ":generateContent"
					}
					assert.Equal(t, wantPath, r.URL.Path)
					assert.Equal(t, "test-key", r.Header.Get("x-goog-api-key"))
					var err error
					requestBody, err = io.ReadAll(r.Body)
					if err != nil {
						http.Error(w, "failed to read request", http.StatusBadRequest)
						return
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
						return
					}
					_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
				}))
				defer server.Close()

				provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{
					APIKey: "test-key", BaseURL: server.URL,
				})
				require.NoError(t, err)
				req := &llm.ChatRequest{
					Model:    tt.model,
					Thinking: &llm.ThinkingRequest{Enabled: true, Effort: llm.ThinkingEffortHigh},
					Messages: []llm.Message{{Role: llm.RoleUser, Content: "Hello"}},
				}

				if stream {
					events, err := provider.ChatStream(context.Background(), req)
					require.NoError(t, err)
					var text string
					for event := range events {
						require.NoError(t, event.Error)
						text += event.Delta
					}
					assert.Equal(t, "ok", text)
				} else {
					_, err = provider.Chat(context.Background(), req)
					require.NoError(t, err)
				}

				var request map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(requestBody, &request))
				var config map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(request["generationConfig"], &config))
				require.Contains(t, config, "thinkingConfig")
				assert.JSONEq(t, tt.want, string(config["thinkingConfig"]))
			})
		}
	}
}

// The parallel calls share a name, so only their IDs distinguish the results.
const toolTurnParts = `[
	{"functionCall":{"id":"fc-a","name":"lookup","args":{"q":"a"}},"thoughtSignature":"c2lnLTE="},
	{"functionCall":{"id":"fc-b","name":"lookup","args":{"q":"b"}}}
]`

// A model turn goes back exactly as received, so its thought signatures
// reach the next request of a tool loop.
func TestChatReplaysModelTurn(t *testing.T) {
	t.Parallel()

	server := generateServer(
		`{"candidates":[{"content":{"role":"model","parts":`+toolTurnParts+`},"finishReason":"STOP"}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}]}`,
	)
	provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	user := llm.Message{Role: llm.RoleUser, Content: "look up a and b"}
	first, err := provider.Chat(context.Background(), &llm.ChatRequest{Model: "gemini-3.8-flash", Messages: []llm.Message{user}})
	require.NoError(t, err)
	require.Len(t, first.ToolCalls, 2)
	require.NotNil(t, first.ProviderState)
	assert.Equal(t, llm.ProviderGemini, first.ProviderState.Provider)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "gemini-3.8-flash",
		Messages: []llm.Message{
			user,
			{Role: llm.RoleAssistant, ToolCalls: first.ToolCalls, ProviderState: first.ProviderState},
			{Role: llm.RoleTool, ToolCallID: first.ToolCalls[1].ID, Content: "B"},
			{Role: llm.RoleTool, ToolCallID: first.ToolCalls[0].ID, Content: "A"},
		},
	})
	require.NoError(t, err)

	requests := server.Requests()
	require.Len(t, requests, 2)
	contents := requests[1]["contents"].([]any)
	require.Len(t, contents, 3)
	turn, err := json.Marshal(contents[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"role":"model","parts":`+toolTurnParts+`}`, string(turn))
	results, err := json.Marshal(contents[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"role":"user","parts":[
		{"functionResponse":{"id":"fc-b","name":"lookup","response":{"result":"B"}}},
		{"functionResponse":{"id":"fc-a","name":"lookup","response":{"result":"A"}}}
	]}`, string(results))
}

// A record from another provider does not replace the turn; the turn is
// rebuilt from its tool calls.
func TestChatIgnoresOtherProviderState(t *testing.T) {
	t.Parallel()

	server := generateServer(`{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
	provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	_, err = provider.Chat(context.Background(), &llm.ChatRequest{
		Model: "gemini-3.8-flash",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "look up a"},
			{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID: "call_0", Type: "function",
					Function: llm.ToolCallFunction{Name: "lookup", Arguments: `{"q":"a"}`},
				}},
				ProviderState: &llm.ProviderState{Provider: llm.ProviderAnthropic, Data: []byte(`[{"type":"thinking"}]`)},
			},
			{Role: llm.RoleTool, ToolCallID: "call_0", Content: "A"},
		},
	})
	require.NoError(t, err)

	contents := server.Requests()[0]["contents"].([]any)
	turn, err := json.Marshal(contents[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"a"}}}]}`, string(turn))
}

type usageRecords []llm.UsageRecord

func (r *usageRecords) RecordLLMUsage(record llm.UsageRecord) { *r = append(*r, record) }

// A blocked prompt still reports its usage, since the call is billed.
func TestChat_PromptBlocked(t *testing.T) {
	t.Parallel()

	server := generateServer(`{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":12,"totalTokenCount":12}}`)
	provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)
	var records usageRecords

	_, err = provider.Chat(llm.WithUsageSink(context.Background(), &records), &llm.ChatRequest{
		Model:    "gemini-3.8-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "blocked prompt"}},
	})
	require.ErrorContains(t, err, "blocked: SAFETY")
	assert.False(t, llm.IsRetryable(err))
	assert.Equal(t, usageRecords{{Provider: "gemini", Model: "gemini-3.8-flash", Usage: llm.Usage{
		PromptTokens: 12, TotalTokens: 12,
	}}}, records)
}

// A candidate blocked without an answer is an error, not an empty answer.
// Thought parts are not an answer.
func TestBlockedCandidate(t *testing.T) {
	t.Parallel()

	for name, content := range map[string]string{
		"no parts":     "",
		"thought only": `"content":{"parts":[{"text":"reasoning","thought":true}]},`,
	} {
		for reason, blocked := range map[string]bool{
			"SAFETY": true, "RECITATION": true, "BLOCKLIST": true, "PROHIBITED_CONTENT": true, "SPII": true,
			"STOP": false, "MAX_TOKENS": false, "MALFORMED_FUNCTION_CALL": false,
		} {
			t.Run(name+"/"+reason, func(t *testing.T) {
				t.Parallel()

				response := `{"candidates":[{` + content + `"finishReason":"` + reason + `"}],"usageMetadata":{"promptTokenCount":12,"totalTokenCount":12}}`
				server := generateServer(response)
				provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
				require.NoError(t, err)
				var records usageRecords

				resp, err := provider.Chat(llm.WithUsageSink(context.Background(), &records), &llm.ChatRequest{
					Model:    "gemini-3.8-flash",
					Messages: []llm.Message{{Role: llm.RoleUser, Content: "prompt"}},
				})

				streamServer := &llmtest.Server{Path: "/models/gemini-3.8-flash:streamGenerateContent", Responses: []string{"data: " + response + "\n\n"}}
				streaming, err2 := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: streamServer.Start(t)})
				require.NoError(t, err2)
				events, err2 := streaming.ChatStream(context.Background(), &llm.ChatRequest{
					Model:    "gemini-3.8-flash",
					Messages: []llm.Message{{Role: llm.RoleUser, Content: "prompt"}},
				})
				require.NoError(t, err2)
				event := <-events

				if !blocked {
					require.NoError(t, err)
					assert.Equal(t, reason, resp.FinishReason)
					require.NoError(t, event.Error)
					return
				}
				for _, err := range []error{err, event.Error} {
					require.ErrorContains(t, err, "blocked: "+reason)
					assert.False(t, llm.IsRetryable(err))
				}
				// The billed usage is still reported.
				assert.Len(t, records, 1)
				require.NotNil(t, event.Usage)
				assert.Equal(t, 12, event.Usage.PromptTokens)
			})
		}
	}
}

func TestChatSkipsThoughtParts(t *testing.T) {
	t.Parallel()

	const rawParts = `[{"text":"internal reasoning","thought":true},{"text":"final answer"}]`
	const response = `{"candidates":[{"content":{"role":"model","parts":` + rawParts + `},"finishReason":"STOP"}]}`

	server := generateServer(response)
	provider, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: server.Start(t)})
	require.NoError(t, err)

	resp, err := provider.Chat(context.Background(), &llm.ChatRequest{
		Model:    "gemini-3.8-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hello"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "final answer", resp.Content)
	require.NotNil(t, resp.ProviderState)
	assert.JSONEq(t, rawParts, string(resp.ProviderState.Data))

	streamServer := &llmtest.Server{
		Path: "/models/gemini-3.8-flash:streamGenerateContent",
		Responses: []string{
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"internal reasoning\",\"thought\":true}]}}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"final \"},{\"text\":\"answer\"}]},\"finishReason\":\"STOP\"}]}\n\n",
		},
	}
	streaming, err := llm.NewProvider(llm.ProviderGemini, llm.Config{APIKey: "test-key", BaseURL: streamServer.Start(t)})
	require.NoError(t, err)

	events, err := streaming.ChatStream(context.Background(), &llm.ChatRequest{
		Model:    "gemini-3.8-flash",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hello"}},
	})
	require.NoError(t, err)
	var text string
	for event := range events {
		require.NoError(t, event.Error)
		text += event.Delta
	}
	assert.Equal(t, "final answer", text)
}
