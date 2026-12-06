// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigatewayold_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aiendpoint"
	"github.com/dagucloud/dagu/v2/internal/aigatewayold"
)

func TestAllow(t *testing.T) {
	t.Parallel()

	anth, oai := aiendpoint.ProtocolAnthropic, aiendpoint.ProtocolOpenAI
	long := strings.Repeat("a", 201)
	tests := []struct {
		name     string
		protocol aiendpoint.Protocol
		method   string
		path     string
		query    string
		route    string
		reason   aigatewayold.Reason
	}{
		{"messages", anth, "POST", "/v1/messages", "", aigatewayold.RouteMessages, ""},
		{"messages beta", anth, "POST", "/v1/messages", "beta=true", aigatewayold.RouteMessages, ""},
		{"count tokens", anth, "POST", "/v1/messages/count_tokens", "beta=true", aigatewayold.RouteCountTokens, ""},
		{"models", anth, "GET", "/v1/models", "limit=5&after_id=x&before_id=y", aigatewayold.RouteModels, ""},
		{"one model", anth, "GET", "/v1/models/claude-sonnet-4-6", "", aigatewayold.RouteModels, ""},
		{"model with a colon and a slash", anth, "GET", "/v1/models/a:b/c.d_e-f", "", aigatewayold.RouteModels, ""},
		{"model with dots", anth, "GET", "/v1/models/a..b", "", "", aigatewayold.ReasonPathNotAllowed},
		{"model too long", anth, "GET", "/v1/models/" + long, "", "", aigatewayold.ReasonPathNotAllowed},
		{"model with a space", anth, "GET", "/v1/models/a b", "", "", aigatewayold.ReasonPathNotAllowed},
		{"empty model", anth, "GET", "/v1/models/", "", "", aigatewayold.ReasonPathNotAllowed},
		{"messages with GET", anth, "GET", "/v1/messages", "", "", aigatewayold.ReasonMethodNotAllowed},
		{"models with POST", anth, "POST", "/v1/models", "", "", aigatewayold.ReasonMethodNotAllowed},
		{"query key not allowed", anth, "POST", "/v1/messages", "x=1", "", aigatewayold.ReasonPathNotAllowed},
		{"query on count tokens only beta", anth, "POST", "/v1/messages/count_tokens", "limit=1", "", aigatewayold.ReasonPathNotAllowed},
		{"query too long", anth, "POST", "/v1/messages", "beta=" + strings.Repeat("a", 2048), "", aigatewayold.ReasonPathNotAllowed},
		{"unknown path", anth, "POST", "/v1/complete", "", "", aigatewayold.ReasonPathNotAllowed},
		{"trailing slash", anth, "POST", "/v1/messages/", "", "", aigatewayold.ReasonPathNotAllowed},
		{"no v1", anth, "POST", "/messages", "", "", aigatewayold.ReasonPathNotAllowed},
		{"traversal", anth, "POST", "/v1/messages/../../admin", "", "", aigatewayold.ReasonPathNotAllowed},
		{"chat completions", oai, "POST", "/v1/chat/completions", "", aigatewayold.RouteChatCompletions, ""},
		{"responses", oai, "POST", "/v1/responses", "", aigatewayold.RouteResponses, ""},
		{"openai models", oai, "GET", "/v1/models", "", aigatewayold.RouteModels, ""},
		{"openai query", oai, "GET", "/v1/models", "limit=1", "", aigatewayold.ReasonPathNotAllowed},
		{"openai uses no messages", oai, "POST", "/v1/messages", "", "", aigatewayold.ReasonPathNotAllowed},
		{"anthropic has no chat", anth, "POST", "/v1/chat/completions", "", "", aigatewayold.ReasonPathNotAllowed},
		{"connect", anth, "CONNECT", "/v1/messages", "", "", aigatewayold.ReasonMethodNotAllowed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			route, failure := aigatewayold.Allow(tc.protocol, tc.method, tc.path, tc.query)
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
	assert.Equal(t, "/anthropic/v1/messages", aigatewayold.UpstreamPath(aiendpoint.ProtocolAnthropic, "/anthropic", "/v1/messages"))
	assert.Equal(t, "/v1/messages", aigatewayold.UpstreamPath(aiendpoint.ProtocolAnthropic, "", "/v1/messages"))
	assert.Equal(t, "/openai/v1/chat/completions", aigatewayold.UpstreamPath(aiendpoint.ProtocolOpenAI, "/openai/v1", "/v1/chat/completions"))
	assert.Equal(t, "/v1/chat/completions", aigatewayold.UpstreamPath(aiendpoint.ProtocolOpenAI, "/v1/", "/v1/chat/completions"))
}

func TestFilterHeaders(t *testing.T) {
	t.Parallel()
	in := http.Header{
		"Content-Type": {"application/json"}, "Accept": {"*/*"}, "User-Agent": {"cli"},
		"Anthropic-Version": {"v"}, "Anthropic-Beta": {"a", "b"}, "Openai-Beta": {"c"},
		"Cookie": {"x"}, "X-Forwarded-For": {"1.2.3.4"}, "Authorization": {"Bearer x"}, "Host": {"evil"},
	}
	out, size, failure := aigatewayold.FilterRequestHeaders(in)
	require.Nil(t, failure)
	assert.Len(t, out, 6)
	assert.Empty(t, out.Get("Cookie"))
	assert.Empty(t, out.Get("Authorization"))
	assert.Equal(t, []string{"a", "b"}, out.Values("Anthropic-Beta"))
	assert.Positive(t, size)

	_, _, failure = aigatewayold.FilterRequestHeaders(http.Header{"Content-Encoding": {"gzip"}})
	require.NotNil(t, failure)

	resp := aigatewayold.FilterResponseHeaders(http.Header{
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
	resp = aigatewayold.FilterResponseHeaders(http.Header{
		"Connection": {"x-internal, X-Debug"}, "X-Internal": {"v"}, "X-Debug": {"v"}, "Retry-After": {"5"},
	})
	assert.Equal(t, http.Header{"Retry-After": {"5"}}, resp)
}

func TestReasonStatuses(t *testing.T) {
	t.Parallel()
	want := map[aigatewayold.Reason]int{
		aigatewayold.ReasonRelayUnauthorized: 401, aigatewayold.ReasonHostNotAllowed: 403, aigatewayold.ReasonPathNotAllowed: 404,
		aigatewayold.ReasonMethodNotAllowed: 405, aigatewayold.ReasonEndpointUnknown: 404, aigatewayold.ReasonEndpointForbidden: 403,
		aigatewayold.ReasonEndpointProtocolMismatch: 400, aigatewayold.ReasonEndpointKeyMissing: 503, aigatewayold.ReasonRequestTooLarge: 413,
		aigatewayold.ReasonResponseTooLarge: 502, aigatewayold.ReasonTooManyStreams: 503, aigatewayold.ReasonEndpointUnavailable: 503,
		aigatewayold.ReasonRelayUnavailable: 503, aigatewayold.ReasonUpstreamError: 502, aigatewayold.ReasonUpstreamTimeout: 504,
	}
	for reason, status := range want {
		assert.Equal(t, status, reason.Status(), string(reason))
	}
	failure, ok := aigatewayold.ParseFailure("endpoint_forbidden: the DAG is not in the allow list")
	require.True(t, ok)
	assert.Equal(t, aigatewayold.ReasonEndpointForbidden, failure.Reason)
	assert.Equal(t, "the DAG is not in the allow list", failure.Message)
	_, ok = aigatewayold.ParseFailure("something else")
	assert.False(t, ok)
}
