// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

// fakeDoer is the gateway behind a relay. It records the requests, and
// answers with handler, or reads the body and answers 200 {"ok":true}.
type fakeDoer struct {
	mu       sync.Mutex
	requests []aigateway.Request
	bodies   []string
	handler  func(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure)
}

func (f *fakeDoer) Do(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(ctx, req, sink)
	}
	body, failure := readFakeBody(req)
	if failure != nil {
		return "", failure
	}
	f.mu.Lock()
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"application/json"}})
	if err := sink.Write(ctx, []byte(`{"ok":true}`)); err != nil {
		return "", aigateway.Fail(aigateway.ReasonCanceled, "gone")
	}
	return "", nil
}

// readFakeBody reads the body of req and admits it, as the gateway does.
func readFakeBody(req aigateway.Request) (string, *aigateway.Failure) {
	body, _ := io.ReadAll(req.Body)
	if req.Admit != nil {
		if failure := req.Admit(body); failure != nil {
			return "", failure
		}
	}
	return string(body), nil
}

func (f *fakeDoer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

var relayConnection = &connection.Connection{Name: "anthropic-main", Workspace: "ops"}

// startRelay starts the relay of an attempt whose requests go to gateway.
func startRelay(t *testing.T, ctx context.Context, gateway aigateway.Doer, log io.Writer) *aigateway.Relay {
	t.Helper()
	return startLimitedRelay(t, ctx, gateway, log, nil)
}

// startLimitedRelay is startRelay for an attempt with the limit of model
// turns turns.
func startLimitedRelay(t *testing.T, ctx context.Context, gateway aigateway.Doer, log io.Writer, turns *aigateway.TurnLimit) *aigateway.Relay {
	t.Helper()
	protocol := connection.ProtocolAnthropicMessages
	relay, err := aigateway.StartRelay(ctx, protocol, func() aigateway.RelayTransport {
		return aigateway.NewTransport(gateway, aigateway.Subject{RunID: "run-1", DAGName: "fix-bug", StepName: "code"}, relayConnection, protocol, log)
	}, log, turns, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = relay.Close() })
	return relay
}

func do(t *testing.T, relay *aigateway.Relay, method, path, body string, header http.Header) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, relay.URL()+path, strings.NewReader(body))
	require.NoError(t, err)
	maps.Copy(req.Header, header)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	return resp
}

func withSecret(relay *aigateway.Relay) http.Header {
	return http.Header{"X-Api-Key": {relay.Secret()}, "Content-Type": {"application/json"}}
}

// String returns what the buffer holds.
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A request with the secret reaches the gateway with its path, query, body,
// and headers, but without the secret.
func TestRelay(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{}
	relay := startRelay(t, context.Background(), gateway, nil)
	assert.True(t, strings.HasPrefix(relay.URL(), "http://127.0.0.1:"))
	assert.NotContains(t, relay.URL(), relay.Secret())
	assert.Len(t, relay.Secret(), 43, "32 random bytes")

	header := withSecret(relay)
	header.Set("Anthropic-Version", "2023-06-01")
	resp := do(t, relay, http.MethodPost, "/v1/messages?beta=true", `{"a":1}`, header)
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, `{"ok":true}`, string(data))

	require.Equal(t, 1, gateway.count())
	req := gateway.requests[0]
	assert.Equal(t, "/v1/messages", req.Path)
	assert.Equal(t, "beta=true", req.RawQuery)
	assert.Equal(t, `{"a":1}`, gateway.bodies[0])
	assert.Equal(t, "2023-06-01", req.Header.Get("Anthropic-Version"))
	assert.Empty(t, req.Header.Get("X-Api-Key"), "the relay secret stays in the relay")
	assert.Equal(t, "code", req.StepName)
	assert.Nil(t, relay.Failure())
}

func TestRelayBearer(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{}
	relay := startRelay(t, context.Background(), gateway, nil)
	resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, http.Header{"Authorization": {"Bearer " + relay.Secret()}})
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, gateway.requests[0].Header.Get("Authorization"), "the relay secret stays in the relay")
}

// A request without the secret in exactly one header gets
// relay_unauthorized in the error format of the protocol, with the headers of
// a refusal that no retry can pass, and never reaches the gateway.
func TestRelaySecret(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{}
	log := &syncBuffer{b: &bytes.Buffer{}}
	relay := startRelay(t, context.Background(), gateway, log)
	other := startRelay(t, context.Background(), gateway, nil)

	for name, header := range map[string]http.Header{
		"None":            {},
		"Wrong":           {"X-Api-Key": {"sk-ant-not-the-secret"}},
		"OtherAttempt":    {"X-Api-Key": {other.Secret()}},
		"BasicScheme":     {"Authorization": {"Basic " + relay.Secret()}},
		"TwoHeaders":      {"X-Api-Key": {relay.Secret()}, "Authorization": {"Bearer " + relay.Secret()}},
		"Prefix":          {"X-Api-Key": {relay.Secret()[:20]}},
		"ExtraCharacters": {"X-Api-Key": {relay.Secret() + "x"}},
		"RepeatedHeader":  {"X-Api-Key": {relay.Secret()}, "Authorization": {"Bearer " + relay.Secret(), "Bearer other"}},
		"KeyAndBasic":     {"X-Api-Key": {relay.Secret()}, "Authorization": {"Basic dXNlcjpwYXNz"}},
		"RepeatedKey":     {"X-Api-Key": {relay.Secret(), relay.Secret()}},
	} {
		resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, header)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, name)
		assert.JSONEq(t, `{"type":"error","error":{"type":"dagu_relay_error","message":"relay_unauthorized: the request has no valid relay secret"}}`, string(body), name)
		assert.Equal(t, "false", resp.Header.Get("X-Should-Retry"), name)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), name)
		assert.Equal(t, `Bearer realm="dagu"`, resp.Header.Get("Www-Authenticate"), name)
	}
	assert.Zero(t, gateway.count())
	assert.Contains(t, log.String(), "model request POST /v1/messages: relay_unauthorized")
	assert.NotContains(t, log.String(), relay.Secret())
	assert.Nil(t, relay.Failure(), "a request without the secret gives the attempt no reason")
}

// The request with which Claude Code warms up its connection has no secret. It
// fails nothing, and the step log does not tell of it.
func TestRelayWarmUp(t *testing.T) {
	t.Parallel()
	gateway, err := aigateway.New(aigateway.Config{Keys: relayKeys{}})
	require.NoError(t, err)
	log := &syncBuffer{b: &bytes.Buffer{}}
	relay := startRelay(t, context.Background(), gateway, log)

	resp := do(t, relay, http.MethodHead, "/api/hello", "", nil)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.NoError(t, relay.Close())
	require.NoError(t, relay.Failure())
	assert.Empty(t, log.String())
}

// The routes of the protocol are the gateway's: a request that the gateway
// refuses gets its reason, and the step log names it.
func TestRelayRoutes(t *testing.T) {
	t.Parallel()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(provider.Close)
	gateway, err := aigateway.New(aigateway.Config{Keys: relayKeys{baseURL: provider.URL}})
	require.NoError(t, err)

	for _, tc := range []struct {
		name, method, path string
		status             int
		reason             string
	}{
		{"OtherPath", http.MethodPost, "/v1/complete", http.StatusNotFound, "path_not_allowed"},
		{"OtherMethod", http.MethodGet, "/v1/messages", http.StatusMethodNotAllowed, "method_not_allowed"},
		{"OtherQuery", http.MethodPost, "/v1/messages?api_key=x", http.StatusNotFound, "path_not_allowed"},
	} {
		log := &syncBuffer{b: &bytes.Buffer{}}
		relay := startRelay(t, context.Background(), gateway, log)
		resp := do(t, relay, tc.method, tc.path, "{}", withSecret(relay))
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, tc.status, resp.StatusCode, tc.name)
		assert.Contains(t, string(body), tc.reason, tc.name)
		// Close returns once each request has settled its reason.
		require.NoError(t, relay.Close())
		assert.ErrorContains(t, relay.Failure(), tc.reason, tc.name)
		assert.Contains(t, log.String(), "model request "+tc.method+" ", tc.name)
	}

	relay := startRelay(t, context.Background(), gateway, nil)
	resp := do(t, relay, http.MethodPost, "/v1/complete", "{}", withSecret(relay))
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp = do(t, relay, http.MethodPost, "/v1/messages", "{}", withSecret(relay))
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, relay.Close())
	assert.Nil(t, relay.Failure(), "the latest request gives the reason")
}

// relayKeys gives the key of every connection, served at baseURL.
type relayKeys struct{ baseURL string }

func (k relayKeys) ModelKey(context.Context, *connection.Connection) (broker.ModelKey, error) {
	return broker.ModelKey{Credential: connection.ModelCredential{Key: "sk-ant-relay-test", Endpoints: map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: k.baseURL, Auth: connection.AuthXAPIKey},
	}}}, nil
}

func (relayKeys) ModelKeyRejected(context.Context, *connection.Connection, int64) error { return nil }

// send writes a raw request to the relay and reads the head of the response.
// The connection stays open until the test ends.
func send(t *testing.T, relay *aigateway.Relay, request string) (net.Conn, *http.Response) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(relay.URL(), "http://"), 3*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(conn, request)
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	return conn, resp
}

// raw sends the bytes to the relay and reads the answer.
func raw(t *testing.T, relay *aigateway.Relay, request string) (int, string) {
	t.Helper()
	_, resp := send(t, relay, request)
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func relayPort(relay *aigateway.Relay) string {
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(relay.URL(), "http://"))
	return port
}

// Only the origin form with the relay's own address as Host passes, so a
// page that a browser of the host loads cannot reach the relay through DNS
// rebinding.
func TestRelayHost(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{}
	relay := startRelay(t, context.Background(), gateway, nil)
	port := relayPort(relay)
	auth := "X-Api-Key: " + relay.Secret() + "\r\n"

	for name, request := range map[string]string{
		"OtherHost":      "POST /v1/messages HTTP/1.1\r\nHost: evil.example\r\n" + auth + "Content-Length: 2\r\n\r\n{}",
		"NoPort":         "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1\r\n" + auth + "Content-Length: 2\r\n\r\n{}",
		"AbsoluteForm":   "POST http://api.anthropic.com/v1/messages HTTP/1.1\r\nHost: api.anthropic.com\r\n" + auth + "Content-Length: 2\r\n\r\n{}",
		"AbsoluteToSelf": "POST http://127.0.0.1:" + port + "/v1/messages HTTP/1.1\r\nHost: 127.0.0.1:" + port + "\r\n" + auth + "Content-Length: 2\r\n\r\n{}",
		"Connect":        "CONNECT api.anthropic.com:443 HTTP/1.1\r\nHost: api.anthropic.com:443\r\n" + auth + "\r\n",
	} {
		status, body := raw(t, relay, request)
		assert.Equal(t, http.StatusForbidden, status, name)
		assert.Contains(t, body, "host_not_allowed", name)
	}

	status, _ := raw(t, relay, "POST /v1/messages HTTP/1.1\r\nHost: localhost:"+port+"\r\n"+auth+"Content-Length: 2\r\n\r\n{}")
	assert.Equal(t, http.StatusOK, status)
	status, _ = raw(t, relay, "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:"+port+"\r\n"+auth+"Content-Length: 2\r\n\r\n{}")
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, 2, gateway.count())
}

func TestRelayPerAttempt(t *testing.T) {
	t.Parallel()
	a := startRelay(t, context.Background(), &fakeDoer{}, nil)
	b := startRelay(t, context.Background(), &fakeDoer{}, nil)
	assert.NotEqual(t, a.Secret(), b.Secret())
	assert.NotEqual(t, a.URL(), b.URL())
}

// Each chunk of a stream reaches the client before the next one exists.
func TestRelayStream(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	gateway := &fakeDoer{handler: func(ctx context.Context, _ aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}})
		_ = sink.Write(ctx, []byte("event: a\n\n"))
		select {
		case <-release:
		case <-ctx.Done():
			return "", aigateway.Fail(aigateway.ReasonCanceled, "gone")
		}
		_ = sink.Write(ctx, []byte("event: b\n\n"))
		return "", nil
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	resp := do(t, relay, http.MethodPost, "/v1/messages", "{}", withSecret(relay))
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		assert.Equal(t, "event: a\n", line)
	case <-time.After(3 * time.Second):
		t.Fatal("the first event did not reach the client before the end of the answer")
	}
	close(release)
	rest, _ := io.ReadAll(reader)
	assert.Contains(t, string(rest), "event: b")
}

// A refusal reads no more of the body: a local process that announces a
// body and sends none still gets the answer, and the connection closes.
func TestRelayRefusalBody(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{handler: func(context.Context, aigateway.Request, aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		return "", aigateway.Fail(aigateway.ReasonPathNotAllowed, "no")
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	port := relayPort(relay)
	for name, tc := range map[string]struct {
		request string
		status  int
	}{
		"NoSecret": {
			request: "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:" + port + "\r\nContent-Length: 2\r\n\r\n",
			status:  http.StatusUnauthorized,
		},
		"Gateway": {
			request: "POST /v1/complete HTTP/1.1\r\nHost: 127.0.0.1:" + port + "\r\nX-Api-Key: " + relay.Secret() +
				"\r\nContent-Length: 2\r\n\r\n",
			status: http.StatusNotFound,
		},
	} {
		conn, resp := send(t, relay, tc.request)
		_ = resp.Body.Close()
		assert.Equal(t, tc.status, resp.StatusCode, name)
		_, err := conn.Read(make([]byte, 1))
		assert.ErrorIs(t, err, io.EOF, "%s: the relay closes the connection", name)
	}
}

// A request without the secret keeps the reason of the attempt, and a path
// with a new line adds no line to the step log.
func TestRelayNoSecretReason(t *testing.T) {
	t.Parallel()
	log := &syncBuffer{b: &bytes.Buffer{}}
	gateway := &fakeDoer{handler: func(context.Context, aigateway.Request, aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		return "", aigateway.Fail(aigateway.ReasonModelNotAllowed, "model %q is not in allowed_models", "m")
	}}
	relay := startRelay(t, context.Background(), gateway, log)
	resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	resp = do(t, relay, http.MethodPost, "/v1/messages", `{}`, nil)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.ErrorIs(t, relay.Failure(), &aigateway.Failure{Reason: aigateway.ReasonModelNotAllowed})

	resp = do(t, relay, http.MethodPost, "/v1/x%0Amodel request forged", `{}`, nil)
	_ = resp.Body.Close()
	assert.NotContains(t, log.String(), "\nmodel request forged")
	resp = do(t, relay, http.MethodPost, "/v1/x%0Amodel request forged", `{}`, withSecret(relay))
	_ = resp.Body.Close()
	assert.NotContains(t, log.String(), "\nmodel request forged")
}

// A refusal that a later request can pass, such as too_many_streams, has no
// x-should-retry header, so the CLI retries it.
func TestRelayRetryHeader(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{handler: func(context.Context, aigateway.Request, aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		return "", aigateway.Fail(aigateway.ReasonTooManyStreams, "the run has 8 open streams")
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("X-Should-Retry"))
}

// An error answer of the provider reaches the CLI with x-should-retry:
// false in place of the provider's own header, so the CLI does not repeat
// it, and a success keeps the provider's header.
func TestRelayProviderRetryHeader(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusOK} {
		gateway := &fakeDoer{handler: func(ctx context.Context, _ aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
			_ = sink.Head(ctx, status, http.Header{"X-Should-Retry": {"true"}})
			_ = sink.Write(ctx, []byte(`{}`))
			return "", nil
		}}
		relay := startRelay(t, context.Background(), gateway, nil)
		resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
		_ = resp.Body.Close()
		want := "false"
		if status == http.StatusOK {
			want = "true"
		}
		assert.Equal(t, status, resp.StatusCode)
		assert.Equal(t, want, resp.Header.Get("X-Should-Retry"), status)
	}
}

// A relay with a turn limit passes the first model turns up to the limit,
// with their bodies, and refuses each later one with max_tool_iterations, a
// 400 that the CLI does not retry, which becomes the reason of the attempt
// and a line of the step log. A POST that is not a turn and a GET pass
// beyond the limit.
func TestRelayTurnLimit(t *testing.T) {
	t.Parallel()
	log := &syncBuffer{b: &bytes.Buffer{}}
	gateway := &fakeDoer{}
	const other = `{"kind":"compaction"}`
	relay := startLimitedRelay(t, context.Background(), gateway, log, &aigateway.TurnLimit{
		Max:    2,
		IsTurn: func(_ http.Header, body []byte) bool { return string(body) != other },
	})
	for _, req := range []struct{ method, body string }{
		{http.MethodPost, `{"turn":1}`}, {http.MethodPost, other}, {http.MethodPost, `{"turn":2}`},
		{http.MethodPost, other}, {http.MethodGet, ""},
	} {
		resp := do(t, relay, req.method, "/v1/messages", req.body, withSecret(relay))
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, req)
	}

	resp := do(t, relay, http.MethodPost, "/v1/messages", `{"turn":3}`, withSecret(relay))
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "false", resp.Header.Get("X-Should-Retry"))
	assert.Contains(t, string(data), "max_tool_iterations: the attempt reached its limit of 2 model turns")
	assert.Equal(t, []string{`{"turn":1}`, other, `{"turn":2}`, other, ""}, gateway.bodies, "the gateway calls no provider for the refused turn")
	assert.ErrorIs(t, relay.Failure(), &aigateway.Failure{Reason: aigateway.ReasonTurnLimit})
	assert.Equal(t, aigateway.KindError, aigateway.ReasonTurnLimit.Kind())
	assert.Contains(t, log.String(), "model request POST /v1/messages: max_tool_iterations: ")
}

// A turn over the limit stays the reason of the attempt when the stream of
// the turn before ends after it.
func TestRelayTurnLimitStays(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	gateway := &fakeDoer{handler: func(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		if _, failure := readFakeBody(req); failure != nil {
			return "", failure
		}
		_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}})
		_ = sink.Write(ctx, []byte("data: 1\n\n"))
		close(started)
		<-release
		return "", aigateway.Fail(aigateway.ReasonUpstreamTimeout, "the stream stalled")
	}}
	relay := startLimitedRelay(t, context.Background(), gateway, nil, &aigateway.TurnLimit{
		Max:    1,
		IsTurn: func(http.Header, []byte) bool { return true },
	})
	stream := do(t, relay, http.MethodPost, "/v1/messages", `{"turn":1}`, withSecret(relay))
	defer func() { _ = stream.Body.Close() }()
	<-started

	resp := do(t, relay, http.MethodPost, "/v1/messages", `{"turn":2}`, withSecret(relay))
	_ = resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	close(release)
	_, _ = io.ReadAll(stream.Body)
	assert.ErrorIs(t, relay.Failure(), &aigateway.Failure{Reason: aigateway.ReasonTurnLimit})
}

// The relay of an attempt with a limit of turns reads no byte of a body
// before the gateway takes the request: a request over the stream limit of
// the run and one that declares more than the request limit are refused
// from their headers.
func TestRelayTurnLimitGatewayFirst(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(provider.Close)
	gateway := relayGateway(t, provider.URL, func(limits *aigateway.Limits) { limits.MaxStreamsPerRun = 1 })
	relay := startLimitedRelay(t, context.Background(), gateway, nil, &aigateway.TurnLimit{
		Max:    5,
		IsTurn: func(http.Header, []byte) bool { return true },
	})
	stream := do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
	defer func() { _ = stream.Body.Close() }()
	defer close(release)
	require.Equal(t, http.StatusOK, stream.StatusCode)

	for _, tc := range []struct {
		length int
		status int
		reason string
	}{
		{length: 2, status: http.StatusServiceUnavailable, reason: "too_many_streams"},
		{length: 16<<20 + 1, status: http.StatusRequestEntityTooLarge, reason: "request_too_large"},
	} {
		_, resp := send(t, relay, "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:"+relayPort(relay)+"\r\nX-Api-Key: "+relay.Secret()+
			"\r\nContent-Length: "+strconv.Itoa(tc.length)+"\r\n\r\n")
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, tc.status, resp.StatusCode, tc.reason)
		assert.Contains(t, string(data), tc.reason)
	}
}

// A body that the gateway did not accept within its timeout counts no turn,
// also when its last byte comes later, so the next request of an attempt
// with a limit of one turn reaches the provider.
func TestRelayTurnLimitTimedOutUpload(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(provider.Close)
	gateway := relayGateway(t, provider.URL, func(limits *aigateway.Limits) { limits.IdleTimeout = 200 * time.Millisecond })
	relay := startLimitedRelay(t, context.Background(), gateway, nil, &aigateway.TurnLimit{
		Max:    1,
		IsTurn: func(http.Header, []byte) bool { return true },
	})

	conn, resp := send(t, relay, "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:"+relayPort(relay)+"\r\nX-Api-Key: "+relay.Secret()+
		"\r\nContent-Length: 2\r\n\r\n{")
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
	require.Contains(t, string(data), "upstream_timeout")
	_, _ = io.WriteString(conn, "}")

	resp = do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(1), calls.Load())
}

// relayGateway returns a gateway that sends each request to baseURL, with
// the limits of Spec 094 that edit changes.
func relayGateway(t *testing.T, baseURL string, edit func(*aigateway.Limits)) *aigateway.Gateway {
	t.Helper()
	limits := aigateway.Limits{
		MaxRequestBytes: 16 << 20, MaxResponseBytes: 1 << 20, MaxHeaderBytes: 32 << 10,
		MaxStreamsPerRun: 8, MaxStreams: 128, ConnectTimeout: 10 * time.Second,
		IdleTimeout: time.Minute, TotalTimeout: time.Hour,
	}
	edit(&limits)
	gateway, err := aigateway.New(aigateway.Config{Keys: relayKeys{baseURL: baseURL}, Limits: limits})
	require.NoError(t, err)
	return gateway
}

// A client that reads nothing does not hold the call: the call ends with its
// own context.
func TestRelaySlowClient(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	gateway := &fakeDoer{handler: func(ctx context.Context, _ aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		defer close(ended)
		callCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		err := sink.Head(callCtx, http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}})
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		for err == nil {
			err = sink.Write(callCtx, chunk)
		}
		return "", aigateway.Fail(aigateway.ReasonUpstreamTimeout, "no byte moved")
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(relay.URL(), "http://"), 3*time.Second)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:"+relayPort(relay)+"\r\nX-Api-Key: "+relay.Secret()+
		"\r\nContent-Length: 2\r\n\r\n{}")
	require.NoError(t, err)

	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the call outlived its context while the client read nothing")
	}
}

// The end of an answer reaches the client however long the provider is
// silent after the last byte: net/http writes the end of a chunked answer
// after the handler returns, with the write deadline that is set then.
func TestCopyAnswerLateEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		listener := nettest.NewPipeListener()
		copied := make(chan error, 1)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			answer, provider := io.Pipe()
			go func() {
				_, _ = io.WriteString(provider, "data: 1\n\n")
				time.Sleep(10 * time.Minute)
				_ = provider.Close()
			}()
			copied <- aigateway.CopyAnswer(http.NewResponseController(w), w, answer)
		})}
		go func() { _ = server.Serve(listener) }()
		defer func() { _ = server.Close() }()
		transport := &http.Transport{DialContext: listener.Dial}
		defer transport.CloseIdleConnections()

		resp, err := (&http.Client{Transport: transport}).Get("http://relay.test/v1/messages")
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, err)
		assert.Equal(t, "data: 1\n\n", string(data))
		assert.NoError(t, <-copied)
	})
}

// A failure after the head breaks the connection, so the client sees no
// clean end, and gives the attempt its reason.
func TestRelayCut(t *testing.T) {
	t.Parallel()
	gateway := &fakeDoer{handler: func(ctx context.Context, _ aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}})
		_ = sink.Write(ctx, []byte("data: 1\n\n"))
		return "", aigateway.Fail(aigateway.ReasonResponseTooLarge, "cut")
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	resp := do(t, relay, http.MethodPost, "/v1/messages", `{}`, withSecret(relay))
	defer func() { _ = resp.Body.Close() }()
	_, err := io.ReadAll(resp.Body)
	assert.Error(t, err, "the client sees a broken stream, not a clean end")
	assert.ErrorIs(t, relay.Failure(), &aigateway.Failure{Reason: aigateway.ReasonResponseTooLarge})
}

// blockingDoer reads the body as the gateway does, opens an answer, then
// waits until its call ends.
func blockingDoer(started, ended chan struct{}) *fakeDoer {
	return &fakeDoer{handler: func(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		_, _ = io.ReadAll(req.Body)
		_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}})
		_ = sink.Write(ctx, []byte("data: 1\n\n"))
		close(started)
		<-ctx.Done()
		close(ended)
		return "", aigateway.Fail(aigateway.ReasonCanceled, "gone")
	}}
}

func TestRelayClientGone(t *testing.T) {
	t.Parallel()
	started, ended := make(chan struct{}), make(chan struct{})
	relay := startRelay(t, context.Background(), blockingDoer(started, ended), nil)
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, relay.URL()+"/v1/messages", strings.NewReader("{}"))
	require.NoError(t, err)
	req.Header = withSecret(relay)
	resp, err := (&http.Client{}).Do(req)
	require.NoError(t, err)
	<-started
	cancel()
	_ = resp.Body.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not end when the client went away")
	}
}

// Close ends the open requests and returns after them, closes the listener
// and its connections, and can run twice. The server closes both together,
// so a connection opened before Close shows it; a dial after Close could
// reach a parallel test that took the freed port.
func TestRelayClose(t *testing.T) {
	t.Parallel()
	started, ended := make(chan struct{}), make(chan struct{})
	relay := startRelay(t, context.Background(), blockingDoer(started, ended), nil)
	idle, err := net.DialTimeout("tcp", strings.TrimPrefix(relay.URL(), "http://"), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = idle.Close() })
	go func() {
		req, _ := http.NewRequest(http.MethodPost, relay.URL()+"/v1/messages", strings.NewReader("{}"))
		req.Header = withSecret(relay)
		if resp, err := (&http.Client{}).Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	<-started
	require.NoError(t, relay.Close())
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the open request ended")
	}
	require.NoError(t, idle.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = idle.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF, "Close closes the open connections")
	require.NoError(t, relay.Close())
}

// A request whose client went away stays open until the gateway is done
// with it, so Close returns only after the gateway's work for the request,
// and the attempt keeps the reason of the provider's answer.
func TestRelayCloseJoins(t *testing.T) {
	t.Parallel()
	release, writeFailed := make(chan struct{}), make(chan struct{})
	gateway := &fakeDoer{handler: func(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
		_, _ = io.ReadAll(req.Body)
		_ = sink.Head(ctx, http.StatusUnauthorized, http.Header{"Content-Type": {"application/json"}})
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		// The writes outlive the call's context, as the bookkeeping of a
		// rejected key does.
		for sink.Write(context.WithoutCancel(ctx), chunk) == nil {
		}
		close(writeFailed)
		<-release
		return aigateway.ReasonKeyRejected, nil
	}}
	relay := startRelay(t, context.Background(), gateway, nil)
	// Registered after startRelay, so it runs before the relay's Close on
	// every exit of the test.
	var releaseOnce sync.Once
	releaseGateway := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseGateway)

	conn, resp := send(t, relay, "POST /v1/messages HTTP/1.1\r\nHost: 127.0.0.1:"+relayPort(relay)+"\r\nX-Api-Key: "+relay.Secret()+
		"\r\nContent-Length: 2\r\n\r\n{}")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	// The client goes away; its body then closes at once.
	_ = conn.Close()
	_ = resp.Body.Close()
	select {
	case <-writeFailed:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay kept writing to a client that went away")
	}

	closed := make(chan struct{})
	go func() {
		_ = relay.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while the gateway still worked on a request")
	case <-time.After(100 * time.Millisecond):
	}
	releaseGateway()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the request ended")
	}
	assert.ErrorIs(t, relay.Failure(), &aigateway.Failure{Reason: aigateway.ReasonKeyRejected})
}

// The relay ends with the context of its attempt.
func TestRelayStepEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	relay := startRelay(t, ctx, &fakeDoer{}, nil)
	cancel()
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", strings.TrimPrefix(relay.URL(), "http://"), time.Second)
		if err != nil {
			return true
		}
		_ = conn.Close()
		return false
	}, 5*time.Second, 10*time.Millisecond, "the listener closes when the attempt ends")
}
