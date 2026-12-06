// Copyright (C) 2026 Yota Hamada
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

// slashKey has a slash, which JSON may escape as \/.
const slashKey = "sk-ab/cd+EF"

// A connection with no key sends no credential header.
func TestKeyless(t *testing.T) {
	t.Parallel()
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer upstream.Close()
	for _, auth := range []connection.Auth{connection.AuthXAPIKey, connection.AuthBearer} {
		src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, auth)
		src.key = ""
		req := request("/v1/messages", `{}`)
		req.Header.Set("X-Api-Key", "placeholder")
		req.Header.Set("Authorization", "Bearer placeholder")
		require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), req, &recSink{})))
		assert.Empty(t, got.Values("X-Api-Key"), auth)
		assert.Empty(t, got.Values("Authorization"), auth)
	}
}

// writeSlowly writes text one byte per flush, so each copy of a secret spans
// many chunks.
func writeSlowly(w http.ResponseWriter, text string) {
	for i := range len(text) {
		_, _ = io.WriteString(w, text[i:i+1])
		w.(http.Flusher).Flush()
	}
}

// Each copy of the key in an answer of any status, as sent or JSON-escaped,
// becomes as many '*' as it has bytes, in the body and the headers, also when
// the copy spans chunks.
func TestMaskAnswer(t *testing.T) {
	t.Parallel()
	forms := map[string]string{
		"raw":            slashKey,
		"escaped slash":  `sk-ab\/cd+EF`,
		"unicode":        `sk-ab/cd+EF`,
		"nested escapes": `sk-ab\\\/cd\\u002bEF`,
	}
	for name, form := range forms {
		for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
			t.Run(name+" "+http.StatusText(status), func(t *testing.T) {
				t.Parallel()
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Echo", "key="+form)
					w.WriteHeader(status)
					writeSlowly(w, `{"text":"`+form+`"}`)
				}))
				defer upstream.Close()
				src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
				src.key = slashKey
				sink := &recSink{}
				require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
				stars := strings.Repeat("*", len(form))
				assert.Equal(t, status, sink.status)
				assert.Equal(t, `{"text":"`+stars+`"}`, sink.body())
				assert.Equal(t, "key="+stars, sink.header.Get("X-Echo"))
			})
		}
	}
}

// The path of a base URL past its origin can hold a secret, so an answer
// never shows it. The path of a preset's own base URL is public.
func TestMaskBaseURL(t *testing.T) {
	t.Parallel()
	const secretPath = "/proxy/tenant-0123456789"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"url":"`+strings.ReplaceAll(r.URL.Path, "/", `\/`)+`"}`)
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL+secretPath, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
	assert.NotContains(t, sink.body(), "tenant-0123456789")
	assert.Contains(t, sink.body(), `\/v1\/messages`)
}

// An answer with a content encoding fails, since masking reads the bytes as
// sent.
func TestEncodedAnswer(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = io.WriteString(w, "compressed")
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	failure := failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.Zero(t, sink.status, "no head is sent")
}

// With allowed_models, a POST body passes only with a top-level model in the
// list, and no body that can select another model reaches the provider.
func TestAllowedModels(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer upstream.Close()

	refused := map[string]string{
		"other model":        `{"model":"claude-opus-4-6"}`,
		"no model":           `{"max_tokens":1}`,
		"model not string":   `{"model":["claude-sonnet-4-6"]}`,
		"repeated model":     `{"model":"claude-sonnet-4-6","model":"claude-opus-4-6"}`,
		"escaped repeat":     `{"model":"claude-sonnet-4-6","model":"claude-opus-4-6"}`,
		"case variant":       `{"model":"claude-sonnet-4-6","Model":"claude-opus-4-6"}`,
		"models":             `{"model":"claude-sonnet-4-6","models":["claude-opus-4-6"]}`,
		"fallbacks":          `{"model":"claude-sonnet-4-6","fallbacks":["claude-opus-4-6"]}`,
		"not an object":      `["claude-sonnet-4-6"]`,
		"trailing value":     `{"model":"claude-sonnet-4-6"}{"model":"claude-opus-4-6"}`,
		"repeated elsewhere": `{"model":"claude-sonnet-4-6","system":"a","system":"b"}`,
	}
	for name, body := range refused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request("/v1/messages", body)
			req.Connection.Model.AllowedModels = []string{"claude-sonnet-4-6"}
			sink := &recSink{}
			failure := failureOnly(newGateway(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(), nil).
				Do(context.Background(), req, sink))
			require.NotNil(t, failure)
			assert.Equal(t, aigateway.ReasonModelNotAllowed, failure.Reason)
			assert.Contains(t, failure.Message, `"cle1"`)
		})
	}

	g := newGateway(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(), nil)
	allowed := request("/v1/messages", `{"model":"claude-sonnet-4-6","max_tokens":1}`)
	allowed.Connection.Model.AllowedModels = []string{"claude-sonnet-4-6"}
	require.Nil(t, failureOnly(g.Do(context.Background(), allowed, &recSink{})))
	list := request("/v1/models", "")
	list.Connection.Model.AllowedModels = []string{"claude-sonnet-4-6"}
	require.Nil(t, failureOnly(g.Do(context.Background(), list, &recSink{})), "a GET of the models list passes")
	assert.Equal(t, int32(2), calls.Load(), "only the allowed requests reach the provider")

}

// A provider's answer passes with its own status and gives the attempt a
// reason. A 401 reports the rejected key to the key source once, with the
// generation that the request read.
func TestAnswerReasons(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		req    aigateway.Request
		want   aigateway.Reason
	}{
		{"key rejected", http.StatusUnauthorized, request("/v1/messages", `{}`), aigateway.ReasonKeyRejected},
		{"model unknown", http.StatusNotFound, request("/v1/messages", `{"model":"claude-sonet-4-6"}`), aigateway.ReasonModelUnknown},
		{"one model unknown", http.StatusNotFound, request("/v1/models/claude-sonet-4-6", ""), aigateway.ReasonModelUnknown},
		{"404 without a model", http.StatusNotFound, request("/v1/messages", `{}`), ""},
		{"rate limited", http.StatusTooManyRequests, request("/v1/messages", `{}`), aigateway.ReasonRateLimited},
		{"forbidden", http.StatusForbidden, request("/v1/messages", `{}`), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer upstream.Close()
			src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
			sink := &recSink{}
			answer, failure := newGateway(t, src, testLimits(), nil).Do(context.Background(), tc.req, sink)
			require.Nil(t, failure)
			assert.Equal(t, tc.status, sink.status)
			assert.Equal(t, tc.want, answer)
			if tc.status == http.StatusUnauthorized {
				assert.Equal(t, []int64{testGeneration}, src.rejected)
			} else {
				assert.Empty(t, src.rejected)
			}
		})
	}
}
