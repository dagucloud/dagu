// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

func TestAllow(t *testing.T) {
	t.Parallel()

	anth, oai, resp := connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat, connection.ProtocolOpenAIResponses
	gem := connection.ProtocolGeminiGenerateContent
	long := strings.Repeat("a", 201)
	tests := []struct {
		name     string
		protocol connection.Protocol
		method   string
		path     string
		query    string
		route    string
		reason   aigateway.Reason
	}{
		{"messages", anth, "POST", "/v1/messages", "", aigateway.RouteMessages, ""},
		{"messages beta", anth, "POST", "/v1/messages", "beta=true", aigateway.RouteMessages, ""},
		{"count tokens", anth, "POST", "/v1/messages/count_tokens", "beta=true", aigateway.RouteCountTokens, ""},
		{"models", anth, "GET", "/v1/models", "limit=5&after_id=x&before_id=y", aigateway.RouteModels, ""},
		{"one model", anth, "GET", "/v1/models/claude-sonnet-4-6", "", aigateway.RouteModels, ""},
		{"model with a colon and a slash", anth, "GET", "/v1/models/a:b/c.d_e-f", "", aigateway.RouteModels, ""},
		{"model with dots", anth, "GET", "/v1/models/a..b", "", "", aigateway.ReasonPathNotAllowed},
		{"model too long", anth, "GET", "/v1/models/" + long, "", "", aigateway.ReasonPathNotAllowed},
		{"model with a space", anth, "GET", "/v1/models/a b", "", "", aigateway.ReasonPathNotAllowed},
		{"empty model", anth, "GET", "/v1/models/", "", "", aigateway.ReasonPathNotAllowed},
		{"messages with GET", anth, "GET", "/v1/messages", "", "", aigateway.ReasonMethodNotAllowed},
		{"models with POST", anth, "POST", "/v1/models", "", "", aigateway.ReasonMethodNotAllowed},
		{"query key not allowed", anth, "POST", "/v1/messages", "x=1", "", aigateway.ReasonPathNotAllowed},
		{"query on count tokens only beta", anth, "POST", "/v1/messages/count_tokens", "limit=1", "", aigateway.ReasonPathNotAllowed},
		{"query too long", anth, "POST", "/v1/messages", "beta=" + strings.Repeat("a", 2048), "", aigateway.ReasonPathNotAllowed},
		{"unknown path", anth, "POST", "/v1/complete", "", "", aigateway.ReasonPathNotAllowed},
		{"trailing slash", anth, "POST", "/v1/messages/", "", "", aigateway.ReasonPathNotAllowed},
		{"no v1", anth, "POST", "/messages", "", "", aigateway.ReasonPathNotAllowed},
		{"traversal", anth, "POST", "/v1/messages/../../admin", "", "", aigateway.ReasonPathNotAllowed},
		{"chat completions", oai, "POST", "/chat/completions", "", aigateway.RouteChatCompletions, ""},
		{"openai models", oai, "GET", "/models", "", aigateway.RouteModels, ""},
		{"openai one model", oai, "GET", "/models/gpt-5", "", aigateway.RouteModels, ""},
		{"openai query", oai, "GET", "/models", "limit=1", "", aigateway.ReasonPathNotAllowed},
		{"openai with v1", oai, "POST", "/v1/chat/completions", "", "", aigateway.ReasonPathNotAllowed},
		{"openai uses no messages", oai, "POST", "/v1/messages", "", "", aigateway.ReasonPathNotAllowed},
		{"openai chat has no responses", oai, "POST", "/responses", "", "", aigateway.ReasonPathNotAllowed},
		{"anthropic has no chat", anth, "POST", "/chat/completions", "", "", aigateway.ReasonPathNotAllowed},
		{"responses", resp, "POST", "/responses", "", aigateway.RouteResponses, ""},
		{"responses models", resp, "GET", "/models", "", aigateway.RouteModels, ""},
		{"responses one model", resp, "GET", "/models/gpt-5", "", aigateway.RouteModels, ""},
		{"responses with GET", resp, "GET", "/responses", "", "", aigateway.ReasonMethodNotAllowed},
		{"responses query", resp, "POST", "/responses", "stream=true", "", aigateway.ReasonPathNotAllowed},
		{"responses with v1", resp, "POST", "/v1/responses", "", "", aigateway.ReasonPathNotAllowed},
		{"one response", resp, "GET", "/responses/resp_1", "", "", aigateway.ReasonPathNotAllowed},
		{"responses compact", resp, "POST", "/responses/compact", "", "", aigateway.ReasonPathNotAllowed},
		{"responses has no chat", resp, "POST", "/chat/completions", "", "", aigateway.ReasonPathNotAllowed},
		{"generate content", gem, "POST", "/v1beta/models/gemini-2.5-flash:generateContent", "", aigateway.RouteGenerateContent, ""},
		{"stream", gem, "POST", "/v1beta/models/gemini-2.5-flash:streamGenerateContent", "alt=sse", aigateway.RouteStreamGenerateContent, ""},
		{"gemini count tokens", gem, "POST", "/v1beta/models/gemini-2.5-flash:countTokens", "", aigateway.RouteCountTokens, ""},
		{"stream with key", gem, "POST", "/v1beta/models/gemini-2.5-flash:streamGenerateContent", "alt=sse&key=x", "", aigateway.ReasonPathNotAllowed},
		{"generate content with alt", gem, "POST", "/v1beta/models/gemini-2.5-flash:generateContent", "alt=sse", "", aigateway.ReasonPathNotAllowed},
		{"other operation", gem, "POST", "/v1beta/models/gemini-2.5-flash:embedContent", "", "", aigateway.ReasonPathNotAllowed},
		{"gemini v1", gem, "POST", "/v1/models/gemini-2.5-flash:generateContent", "", "", aigateway.ReasonPathNotAllowed},
		{"tuned model", gem, "POST", "/v1beta/tunedModels/t:generateContent", "", "", aigateway.ReasonPathNotAllowed},
		{"model of two segments", gem, "POST", "/v1beta/models/a/b:generateContent", "", "", aigateway.ReasonPathNotAllowed},
		{"model with dots", gem, "POST", "/v1beta/models/..:generateContent", "", "", aigateway.ReasonPathNotAllowed},
		{"no model", gem, "POST", "/v1beta/models/:generateContent", "", "", aigateway.ReasonPathNotAllowed},
		{"gemini models", gem, "GET", "/v1beta/models", "", "", aigateway.ReasonPathNotAllowed},
		{"gemini one model", gem, "GET", "/v1beta/models/gemini-2.5-flash", "", "", aigateway.ReasonPathNotAllowed},
		{"generate content with GET", gem, "GET", "/v1beta/models/gemini-2.5-flash:generateContent", "", "", aigateway.ReasonMethodNotAllowed},
		{"protocol not served", connection.Protocol("other"), "POST", "/responses", "", "", aigateway.ReasonProtocolMismatch},
		{"connect", anth, "CONNECT", "/v1/messages", "", "", aigateway.ReasonMethodNotAllowed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			route, failure := aigateway.Allow(tc.protocol, tc.method, tc.path, tc.query)
			if tc.reason != "" {
				require.NotNil(t, failure)
				assert.Equal(t, tc.reason, failure.Reason)
				return
			}
			require.Nil(t, failure)
			assert.Equal(t, tc.route, route.Name)
		})
	}
}

func TestUpstreamPath(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "/anthropic/v1/messages", aigateway.UpstreamPath("/anthropic", "/v1/messages"))
	assert.Equal(t, "/v1/messages", aigateway.UpstreamPath("", "/v1/messages"))
	assert.Equal(t, "/openai/v1/chat/completions", aigateway.UpstreamPath("/openai/v1", "/chat/completions"))
	assert.Equal(t, "/v1/chat/completions", aigateway.UpstreamPath("/v1/", "/chat/completions"))
}

func TestFilterHeaders(t *testing.T) {
	t.Parallel()
	in := http.Header{
		"Content-Type": {"application/json"}, "Accept": {"*/*"}, "User-Agent": {"cli"},
		"Anthropic-Version": {"v"}, "Anthropic-Beta": {"a", "b"}, "Openai-Beta": {"c"},
		"Cookie": {"x"}, "X-Forwarded-For": {"1.2.3.4"}, "Authorization": {"Bearer x"}, "Host": {"evil"},
	}
	out, size, failure := aigateway.FilterRequestHeaders(in)
	require.Nil(t, failure)
	assert.Len(t, out, 6)
	assert.Empty(t, out.Get("Cookie"))
	assert.Empty(t, out.Get("Authorization"))
	assert.Equal(t, []string{"a", "b"}, out.Values("Anthropic-Beta"))
	assert.Positive(t, size)

	// A content-encoding field refuses the request, even an empty one.
	for _, values := range [][]string{{"gzip"}, {"", "gzip"}, {""}} {
		_, _, failure = aigateway.FilterRequestHeaders(http.Header{"Content-Encoding": values})
		require.NotNil(t, failure, "%q", values)
		assert.Equal(t, aigateway.ReasonRequestNotAllowed, failure.Reason)
	}

	resp := aigateway.FilterResponseHeaders(http.Header{
		"Retry-After": {"5"}, "Set-Cookie": {"a"}, "Connection": {"close"}, "Transfer-Encoding": {"chunked"},
		"Proxy-Authenticate": {"x"}, "Proxy-Foo": {"x"}, "Content-Type": {"text/event-stream"},
		"X-Ratelimit-Limit": {"1"}, "Upgrade": {"h2c"},
	})
	assert.Equal(t, "5", resp.Get("Retry-After"))
	assert.Equal(t, "1", resp.Get("X-Ratelimit-Limit"))
	assert.Equal(t, "text/event-stream", resp.Get("Content-Type"))
	for _, name := range []string{"Set-Cookie", "Connection", "Transfer-Encoding", "Proxy-Authenticate", "Proxy-Foo", "Upgrade"} {
		assert.Empty(t, resp.Get(name), name)
	}

	// A header named in Connection is hop-by-hop too (RFC 9110, section 7.6.1).
	resp = aigateway.FilterResponseHeaders(http.Header{
		"Connection": {"x-internal, X-Debug"}, "X-Internal": {"v"}, "X-Debug": {"v"}, "Retry-After": {"5"},
	})
	assert.Equal(t, http.Header{"Retry-After": {"5"}}, resp)
}

func TestReasonStatuses(t *testing.T) {
	t.Parallel()
	want := map[aigateway.Reason]int{
		aigateway.ReasonRequestNotAllowed: 400, aigateway.ReasonModelNotAllowed: 400, aigateway.ReasonPathNotAllowed: 404, aigateway.ReasonMethodNotAllowed: 405,
		aigateway.ReasonConnectionUnknown: 404, aigateway.ReasonProtocolMismatch: 400,
		aigateway.ReasonKeyMissing: 503, aigateway.ReasonReconnectRequired: 401, aigateway.ReasonRequestTooLarge: 413,
		aigateway.ReasonResponseTooLarge: 502, aigateway.ReasonTooManyStreams: 503, aigateway.ReasonConnectionUnavailable: 503,
		aigateway.ReasonRelayUnavailable: 503, aigateway.ReasonUpstreamError: 502, aigateway.ReasonUpstreamTimeout: 504,
	}
	for reason, status := range want {
		assert.Equal(t, status, reason.Status(), string(reason))
	}
}

// A refusal and a provider's answer give the attempt the kind of Spec 094,
// "Failure Reasons".
func TestReasonKinds(t *testing.T) {
	t.Parallel()
	want := map[aigateway.Reason]aigateway.Kind{
		aigateway.ReasonReconnectRequired: aigateway.KindAuthRequired,
		aigateway.ReasonKeyRejected:       aigateway.KindAuthRequired,
		aigateway.ReasonRateLimited:       aigateway.KindRateLimited,
		aigateway.ReasonModelUnknown:      aigateway.KindError,
		aigateway.ReasonModelNotAllowed:   aigateway.KindError,
		aigateway.ReasonUpstreamTimeout:   aigateway.KindError,
	}
	for reason, kind := range want {
		assert.Equal(t, kind, reason.Kind(), string(reason))
	}
}
