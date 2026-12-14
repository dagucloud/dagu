// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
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

// A POST /responses body with a top-level background other than false or
// null, or one that the rule cannot read, is refused with
// request_not_allowed and never reaches the provider, since a background
// response runs on, billed, after its stream ends (Spec 094, "Allowed
// Requests").
func TestResponsesBackground(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolOpenAIResponses, connection.AuthBearer)
	g := newGateway(t, src, testLimits(), nil)

	refused := map[string]string{
		"background":      `{"model":"gpt-5","background":true}`,
		"spaced":          `{"model":"gpt-5","background": true }`,
		"repeated key":    `{"background":false,"background":true}`,
		"letter case":     `{"Background":true}`,
		"not an object":   `[{"background":true}]`,
		"two JSON values": `{"model":"gpt-5"}{"background":true}`,
		"not JSON":        `background=true`,
		// A provider may read any value but false or null as true.
		"number": `{"model":"gpt-5","background":1}`,
		"string": `{"model":"gpt-5","background":"true"}`,
		"array":  `{"model":"gpt-5","background":[true]}`,
	}
	for name, body := range refused {
		failure := failureOnly(g.Do(context.Background(), requestFor(connection.ProtocolOpenAIResponses, "/responses", body), &recSink{}))
		require.NotNil(t, failure, name)
		assert.Equal(t, aigateway.ReasonRequestNotAllowed, failure.Reason, name)
	}
	assert.Zero(t, calls.Load(), "no refused request reaches the provider")

	// A refusal never echoes a key that the client chose, which can be of
	// any size and hold any text.
	long := strings.Repeat("k", 4096)
	for _, body := range []string{`{"` + long + `":1,"` + long + `":2}`, `{"BACKGROUND` + long + `":1,"bAckground":true}`} {
		failure := failureOnly(g.Do(context.Background(), requestFor(connection.ProtocolOpenAIResponses, "/responses", body), &recSink{}))
		require.NotNil(t, failure)
		assert.NotContains(t, failure.Error(), "kkkk")
		assert.NotContains(t, failure.Error(), "bAckground")
	}

	for _, body := range []string{`{"model":"gpt-5"}`, `{"model":"gpt-5","background":false}`, `{"model":"gpt-5","background":null}`} {
		require.Nil(t, failureOnly(g.Do(context.Background(), requestFor(connection.ProtocolOpenAIResponses, "/responses", body), &recSink{})), body)
	}
	assert.Equal(t, int32(3), calls.Load())
}

// writeSlowly writes text one byte per flush, so each copy of a secret spans
// many chunks.
func writeSlowly(w http.ResponseWriter, text string) {
	for i := range len(text) {
		_, _ = io.WriteString(w, text[i:i+1])
		w.(http.Flusher).Flush()
	}
}

// Each copy of the key in an answer of any status, as sent, JSON-escaped,
// percent-encoded, or in another letter case, becomes as many '*' as it has
// bytes, in the body and the headers, also when the copy spans chunks.
func TestMaskAnswer(t *testing.T) {
	t.Parallel()
	forms := map[string]string{
		"raw":             slashKey,
		"escaped slash":   `sk-ab\/cd+EF`,
		"unicode":         `\u0073k-ab\u002Fcd\u002bEF`,
		"nested escapes":  `sk-ab\\\/cd\\u002bEF`,
		"percent-encoded": `sk-ab%2Fcd%2BEF`,
		"letter case":     `SK-AB/CD+ef`,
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
// never shows it, bare or inside a URL. A path that a preset publishes as its
// default, such as /v1, is public for every connection, so model output that
// holds it stays intact.
func TestMaskBaseURL(t *testing.T) {
	t.Parallel()
	const echo = `{"a":"https://api.example.com/v1/users","b":"/v1/users","c":"/gw/tok-9f2e/x","d":"https://api.example.com/gw/tok-9f2e/y"}`
	masked := strings.ReplaceAll(echo, "/gw/tok-9f2e", strings.Repeat("*", len("/gw/tok-9f2e")))
	tests := map[string]struct{ path, want string }{
		"preset path":                 {"/v1", echo},
		"preset path, trailing slash": {"/v1/", echo},
		"token path":                  {"/gw/tok-9f2e", masked},
		"token path, trailing slash":  {"/gw/tok-9f2e/", masked},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, echo)
			}))
			defer upstream.Close()
			src := sourceFor(upstream.URL+tc.path, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
			sink := &recSink{}
			require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
			assert.Equal(t, tc.want, sink.body())
		})
	}
}

// The path of the models URL can hold a secret as a base URL path can, so
// an answer never shows it. A secret path is masked as stored, decoded, and
// percent-encoded, and without its leading slash when it has more than one
// segment. The key is masked as sent, whatever escapes it holds.
func TestMaskURLEchoes(t *testing.T) {
	t.Parallel()
	const path = "/gw/tok-9f2e"
	tests := map[string]struct{ base, models, key, echo string }{
		"models URL path":          {models: "https://models.example.com" + path, echo: path},
		"percent-encoded":          {base: path, echo: "%2Fgw%2fTOK-9f2e"},
		"no leading slash":         {base: path, echo: "gw/tok-9f2e"},
		"escaped as sent":          {base: "/gw%2Ftok-9f2e", echo: "/gw%2Ftok-9f2e"},
		"escaped, decoded":         {base: "/gw%2Ftok-9f2e", echo: "/gw/tok-9f2e"},
		"escaped slash at the end": {base: "/gw/token%2F", echo: "/gw/token"},
		"key as sent":              {key: "sk-%25%34%31-tok", echo: "sk-%25%34%31-tok"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"text":"`+tc.echo+` x"}`)
			}))
			defer upstream.Close()
			src := sourceFor(upstream.URL+tc.base, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
			src.modelsURL = tc.models
			if tc.key != "" {
				src.key = tc.key
			}
			sink := &recSink{}
			require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
			assert.Equal(t, `{"text":"`+strings.Repeat("*", len(tc.echo))+` x"}`, sink.body())
		})
	}
}

// A secret path with a long run of encoded backslashes, whose forms have
// several lengths each, masks an answer that starts the path and goes on
// with backslashes in time linear in its length.
func TestMaskBackslashRun(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "/gw/"+strings.Repeat(`\`, 4096))
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL+"/gw/"+strings.Repeat("%5C", 40)+"x", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	done := make(chan *aigateway.Failure, 1)
	go func() {
		done <- failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
	}()
	select {
	case failure := <-done:
		require.Nil(t, failure)
	case <-time.After(5 * time.Second):
		t.Fatal("masking took more than 5s")
	}
}

// A path of one segment is masked only with its leading slash, so an answer
// keeps the same word elsewhere.
func TestMaskOneSegmentPath(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"text":"see /proxy and the proxy"}`)
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL+"/proxy", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
	assert.Equal(t, `{"text":"see ****** and the proxy"}`, sink.body())
}

// A header name can echo the key as a value can, so it is masked too.
func TestMaskHeaderName(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Echo-"+realKey, "v")
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)))
	assert.Equal(t, []string{"v"}, sink.header.Values("X-Echo-"+strings.Repeat("*", len(realKey))))
	for name := range sink.header {
		assert.NotContains(t, strings.ToLower(name), strings.ToLower(realKey))
	}
}

// A failed call to the provider leaves no path of the base URL in the log
// line or in the failure: only its origin and a fixed cause.
func TestUpstreamErrorHidesThePath(t *testing.T) {
	t.Parallel()
	origin := "http://" + nettest.RefusedAddr

	buf := &syncBuffer{b: &bytes.Buffer{}}
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithWriter(buf), logger.WithFormat("json"), logger.WithQuiet()))
	src := sourceFor(origin+"/gw/tok-9f2e", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	failure := failureOnly(newGateway(t, src, testLimits(), nil).Do(ctx, request("/v1/messages", `{}`), &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.Equal(t, "upstream_error: the upstream refused the connection", failure.Error())

	buf.mu.Lock()
	line := buf.b.String()
	buf.mu.Unlock()
	assert.Contains(t, line, `"origin":"`+origin+`"`)
	assert.NotContains(t, line, "tok-9f2e")
	assert.NotContains(t, line, "/v1/messages")
}

// An answer with a content encoding fails, since masking reads the bytes as
// sent: on any header line, and without the value in the failure. The status
// still gives its reason, so a compressed 401 marks the key rejected.
func TestEncodedAnswer(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Encoding", "identity")
		w.Header().Add("Content-Encoding", "x-secret-coding")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "compressed")
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	answer, failure := newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.NotContains(t, failure.Error(), "x-secret-coding")
	assert.Zero(t, sink.status, "no head is sent")
	assert.Equal(t, aigateway.ReasonKeyRejected, answer)
	assert.Equal(t, []int64{testGeneration}, src.rejected)
}

// A stream that breaks while bytes are held back drops them: the start of
// an echoed key never reaches the client in clear.
func TestBrokenStreamDropsHeldBytes(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// The body ends before its declared length, so the read fails.
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, `{"text":"`+realKey[:10])
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	failure := failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink))
	require.NotNil(t, failure)
	assert.Equal(t, `{"text":"`, sink.body())
}

// Two gateways of one process share its stream limit.
func TestSharedStreams(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "x")
		w.(http.Flusher).Flush()
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	limits := testLimits()
	limits.MaxStreams = 1
	streams := aigateway.NewStreams(limits)
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	gateways := make([]*aigateway.Gateway, 2)
	for i := range gateways {
		g, err := aigateway.New(aigateway.Config{Keys: src, Limits: limits, Streams: streams})
		require.NoError(t, err)
		gateways[i] = g
	}

	opened := make(chan struct{})
	done := make(chan *aigateway.Failure, 1)
	go func() {
		req := request("/v1/messages", `{}`)
		req.AttemptKey = "run-a"
		done <- failureOnly(gateways[0].Do(context.Background(), req, &recSink{onChnk: func(int) { close(opened) }}))
	}()
	await(t, opened, done)
	req := request("/v1/messages", `{}`)
	req.AttemptKey = "run-b"
	failure := failureOnly(gateways[1].Do(context.Background(), req, &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonTooManyStreams, failure.Reason)
	close(hold)
	assert.Nil(t, <-done)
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
		"escaped repeat":     `{"model":"claude-sonnet-4-6","mod\u0065l":"claude-opus-4-6"}`,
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

// A provider's answer passes with its own status, and one with a status of
// 400 or more gives the attempt a reason. A 401 reports the rejected key to
// the key source once, with the generation that the request read.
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
		{"404 without a model", http.StatusNotFound, request("/v1/messages", `{}`), aigateway.ReasonProviderError},
		{"rate limited", http.StatusTooManyRequests, request("/v1/messages", `{}`), aigateway.ReasonRateLimited},
		{"bad request", http.StatusBadRequest, request("/v1/messages", `{}`), aigateway.ReasonProviderError},
		{"forbidden", http.StatusForbidden, request("/v1/messages", `{}`), aigateway.ReasonProviderError},
		{"server error", http.StatusInternalServerError, request("/v1/messages", `{}`), aigateway.ReasonProviderError},
		{"ok", http.StatusOK, request("/v1/messages", `{}`), ""},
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

// A base URL path with an escaped separator reaches the provider as stored.
func TestEscapedBasePath(t *testing.T) {
	t.Parallel()
	var got string
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RequestURI }))
	defer upstream.Close()
	src := sourceFor(upstream.URL+"/a%2Fb", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	require.Nil(t, failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{})))
	assert.Equal(t, "/a%2Fb/v1/messages", got)
}

// A request body whose bytes keep moving within the idle timeout is read to
// its end, though the whole read takes longer than the timeout.
func TestSlowBodyStaysAlive(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	defer upstream.Close()
	limits := testLimits()
	limits.IdleTimeout = 500 * time.Millisecond
	reader, writer := io.Pipe()
	// A write returns once the gateway took the bytes, so the clock starts
	// after the read began. The read lasts twice the timeout, so the idle
	// timer fires within it even when it starts a little after the read.
	// Gaps of a tenth of the timeout leave room for a slow scheduler.
	go func() {
		_, _ = io.WriteString(writer, "{")
		start := time.Now()
		for time.Since(start) < 2*limits.IdleTimeout {
			time.Sleep(limits.IdleTimeout / 10)
			_, _ = io.WriteString(writer, " ")
		}
		_, _ = io.WriteString(writer, "}")
		_ = writer.Close()
	}()
	req := request("/v1/messages", `{}`)
	req.ContentLength = -1
	req.Body = reader
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	require.Nil(t, failureOnly(newGateway(t, src, limits, nil).Do(context.Background(), req, &recSink{})))
}
