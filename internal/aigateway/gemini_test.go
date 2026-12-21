// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	gemini       = connection.ProtocolGeminiGenerateContent
	geminiStream = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
	geminiBody   = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
)

// startGeminiRelay starts the relay of an attempt whose CLI uses
// gemini-generate-content through gateway.
func startGeminiRelay(t *testing.T, gateway aigateway.Doer, turns *aigateway.TurnLimit) *aigateway.Relay {
	t.Helper()
	relay, err := aigateway.StartRelay(context.Background(), gemini, func() aigateway.RelayTransport {
		subject := aigateway.Subject{RunID: "run-1", DAGName: "fix-bug", StepName: "code", AttemptKey: "run-1"}
		return aigateway.NewTransport(gateway, subject, testConnection(), gemini, nil)
	}, nil, turns, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = relay.Close() })
	return relay
}

// The CLI sends the relay secret as its API key, in x-goog-api-key or in
// the query parameter key. The provider gets the stored key in
// x-goog-api-key and never the secret, and the client gets the streamed
// events as sent, with each copy of the key masked. A secret in both
// places is refused.
func TestGeminiRelay(t *testing.T) {
	t.Parallel()
	events := []string{
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"STUB"}]},"index":0}]}` + "\r\n\r\n",
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"` + realKey + `"}]},"finishReason":"STOP","index":0}],` +
			`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}` + "\r\n\r\n",
	}
	for name, secretIn := range map[string]func(secret string) (query string, header http.Header){
		"Header": func(secret string) (string, http.Header) {
			return "?alt=sse", http.Header{"X-Goog-Api-Key": {secret}}
		},
		"Query": func(secret string) (string, http.Header) { return "?alt=sse&key=" + secret, http.Header{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			type call struct {
				uri, body string
				header    http.Header
			}
			calls := make(chan call, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				calls <- call{uri: r.URL.RequestURI(), body: string(data), header: r.Header.Clone()}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, event := range events {
					_, _ = io.WriteString(w, event)
					w.(http.Flusher).Flush()
				}
			}))
			defer upstream.Close()
			gateway := newGateway(t, sourceFor(upstream.URL, gemini, connection.AuthXGoogAPIKey), testLimits(), nil)
			relay := startGeminiRelay(t, gateway, nil)

			query, header := secretIn(relay.Secret())
			header.Set("Content-Type", "application/json")
			resp := do(t, relay, http.MethodPost, geminiStream+query, geminiBody, header)
			data, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, strings.ReplaceAll(strings.Join(events, ""), realKey, strings.Repeat("*", len(realKey))), string(data))

			got := <-calls
			assert.Equal(t, geminiStream+"?alt=sse", got.uri)
			assert.Equal(t, geminiBody, got.body)
			assert.Equal(t, realKey, got.header.Get("X-Goog-Api-Key"))
			for field, values := range got.header {
				assert.NotContains(t, strings.Join(values, " "), relay.Secret(), field)
			}
			require.NoError(t, relay.Close())
			assert.Nil(t, relay.Failure())
		})
	}

	relay := startGeminiRelay(t, &fakeDoer{}, nil)
	resp := do(t, relay, http.MethodPost, geminiStream+"?alt=sse&key="+relay.Secret(), geminiBody,
		http.Header{"X-Goog-Api-Key": {relay.Secret()}})
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.JSONEq(t, `{"error":{"code":401,"message":"relay_unauthorized: the request has no valid relay secret","status":"UNAUTHENTICATED"}}`, string(data))
}

// With allowed_models, a request of the Gemini API passes only when the
// model that its path names is in the list, so a helper call of the CLI on
// a model of its own does not, and a body that names a model beside the
// path never reaches the provider.
func TestGeminiAllowedModels(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	g := newGateway(t, sourceFor(upstream.URL, gemini, connection.AuthXGoogAPIKey), testLimits(), nil)
	send := func(path, body string) *aigateway.Failure {
		req := requestFor(gemini, path, body)
		req.Connection.Model.AllowedModels = []string{"gemini-2.5-flash"}
		return failureOnly(g.Do(context.Background(), req, &recSink{}))
	}

	failure := send("/v1beta/models/gemini-3-flash-preview:generateContent", geminiBody)
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonModelNotAllowed, failure.Reason)
	assert.Contains(t, failure.Message, `model "gemini-3-flash-preview" is not in allowed_models`)
	for _, body := range []string{
		`{"model":"models/gemini-3-pro-preview","contents":[]}`,
		`{"Model":"models/gemini-3-pro-preview","contents":[]}`,
	} {
		failure = send(geminiStream, body)
		require.NotNil(t, failure, body)
		assert.Equal(t, aigateway.ReasonModelNotAllowed, failure.Reason, body)
	}
	require.Nil(t, send(geminiStream, geminiBody))
	assert.Equal(t, int32(1), calls.Load(), "only the allowed request reaches the provider")
}

// Gemini answers a key that it does not accept with a 400 whose ErrorInfo
// names API_KEY_INVALID. That answer, as a 401 does, gives key_rejected and
// reports the key to the key source, while another 400 or a 403 gives
// provider_error. Each answer reaches the client with its own status and
// body.
func TestGeminiAnswerReasons(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   aigateway.Reason
	}{
		{"key not valid", http.StatusBadRequest, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT",` +
			`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID","domain":"googleapis.com"}]}}`, aigateway.ReasonKeyRejected},
		{"bad request", http.StatusBadRequest, `{"error":{"code":400,"message":"Invalid JSON payload","status":"INVALID_ARGUMENT"}}`, aigateway.ReasonProviderError},
		{"unauthenticated", http.StatusUnauthorized, `{"error":{"code":401,"message":"no","status":"UNAUTHENTICATED"}}`, aigateway.ReasonKeyRejected},
		{"permission denied", http.StatusForbidden, `{"error":{"code":403,"message":"no","status":"PERMISSION_DENIED"}}`, aigateway.ReasonProviderError},
		{"model unknown", http.StatusNotFound, `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`, aigateway.ReasonModelUnknown},
		{"quota", http.StatusTooManyRequests, `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`, aigateway.ReasonRateLimited},
		{"internal", http.StatusInternalServerError, `{"error":{"code":500,"message":"internal","status":"INTERNAL"}}`, aigateway.ReasonProviderError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			src := sourceFor(upstream.URL, gemini, connection.AuthXGoogAPIKey)
			sink := &recSink{}
			answer, failure := newGateway(t, src, testLimits(), nil).Do(context.Background(), requestFor(gemini, geminiStream, geminiBody), sink)
			require.Nil(t, failure)
			assert.Equal(t, tc.status, sink.status)
			assert.Equal(t, tc.body, sink.body())
			assert.Equal(t, tc.want, answer)
			if tc.want == aigateway.ReasonKeyRejected {
				assert.Equal(t, []int64{testGeneration}, src.rejected)
			} else {
				assert.Empty(t, src.rejected)
			}
		})
	}
}

// A relay with a limit of model turns counts each request of the Gemini API
// that asks the model for an answer, and never a countTokens request.
func TestGeminiTurnLimit(t *testing.T) {
	t.Parallel()
	relay := startGeminiRelay(t, &fakeDoer{}, &aigateway.TurnLimit{Max: 1, IsTurn: func(http.Header, []byte) bool { return true }})
	header := http.Header{"X-Goog-Api-Key": {relay.Secret()}}
	for _, path := range []string{geminiStream + "?alt=sse", "/v1beta/models/gemini-2.5-flash:countTokens"} {
		resp := do(t, relay, http.MethodPost, path, geminiBody, header)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
	}

	resp := do(t, relay, http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", geminiBody, header)
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.JSONEq(t, `{"error":{"code":400,"message":"max_tool_iterations: the attempt reached its limit of 1 model turns","status":"INVALID_ARGUMENT"}}`, string(data))
}
