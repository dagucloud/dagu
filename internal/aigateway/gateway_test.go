// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

const realKey = "sk-real-0123456789-SECRET"

// fakeSource is a KeySource with one stored credential of generation 7.
type fakeSource struct {
	mu        sync.Mutex
	endpoints map[connection.Protocol]connection.ModelEndpoint
	key       string
	modelsURL string
	readErr   error
	// rejected holds the generation of each ModelKeyRejected call.
	rejected []int64
}

const testGeneration = 7

func (f *fakeSource) ModelKey(context.Context, *connection.Connection) (broker.ModelKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return broker.ModelKey{}, f.readErr
	}
	return broker.ModelKey{Credential: connection.ModelCredential{
		Key: f.key, Endpoints: f.endpoints, ModelsURL: connection.CustomModelsURL{URL: f.modelsURL},
	}, Generation: testGeneration}, nil
}

func (f *fakeSource) ModelKeyRejected(_ context.Context, _ *connection.Connection, generation int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejected = append(f.rejected, generation)
	return nil
}

func (f *fakeSource) setKey(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.key = key
}

// recSink records the response and the time of each chunk.
type recSink struct {
	mu     sync.Mutex
	status int
	header http.Header
	chunks [][]byte
	times  []time.Time
	onChnk func(n int)
}

func (s *recSink) Head(_ context.Context, status int, header http.Header) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.header = status, header
	return nil
}

func (s *recSink) Write(_ context.Context, chunk []byte) error {
	s.mu.Lock()
	s.chunks = append(s.chunks, append([]byte(nil), chunk...))
	s.times = append(s.times, time.Now())
	n := len(s.chunks)
	cb := s.onChnk
	s.mu.Unlock()
	if cb != nil {
		cb(n)
	}
	return nil
}

func (s *recSink) body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(bytes.Join(s.chunks, nil))
}

func testLimits() aigateway.Limits {
	return aigateway.Limits{
		MaxRequestBytes:       1 << 20,
		MaxResponseBytes:      1 << 20,
		MaxHeaderBytes:        4096,
		MaxStreamsPerRun:      2,
		MaxStreams:            8,
		ConnectTimeout:        2 * time.Second,
		ResponseHeaderTimeout: 2 * time.Second,
		IdleTimeout:           2 * time.Second,
		TotalTimeout:          10 * time.Second,
	}
}

func newGateway(t *testing.T, src *fakeSource, limits aigateway.Limits, audit aigateway.AuditFunc) *aigateway.Gateway {
	t.Helper()
	g, err := aigateway.NewWithAudit(aigateway.Config{Keys: src, Limits: limits}, audit)
	require.NoError(t, err)
	return g
}

// sourceFor returns a source whose connection serves protocol at url.
func sourceFor(url string, protocol connection.Protocol, auth connection.Auth) *fakeSource {
	return &fakeSource{
		endpoints: map[connection.Protocol]connection.ModelEndpoint{protocol: {BaseURL: url, Auth: auth}},
		key:       realKey,
	}
}

func testConnection() *connection.Connection {
	return &connection.Connection{
		Workspace: "ops", Name: "cle1", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom"},
	}
}

func request(path string, body string) aigateway.Request {
	return requestFor(connection.ProtocolAnthropicMessages, path, body)
}

func requestFor(protocol connection.Protocol, path string, body string) aigateway.Request {
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	return aigateway.Request{
		Subject:       aigateway.Subject{RunID: "run-1", DAGName: "fix-bug", StepName: "code", WorkerID: "w1", AttemptKey: "key-1"},
		Connection:    testConnection(),
		Protocol:      protocol,
		Method:        method,
		Path:          path,
		Header:        http.Header{"Content-Type": {"application/json"}},
		ContentLength: int64(len(body)),
		Body:          strings.NewReader(body),
	}
}

func TestDo_AuthForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		auth    connection.Auth
		wantKey string // the header that holds the key
		wantHdr string // the value of that header
	}{
		{"x-api-key", connection.AuthXAPIKey, "X-Api-Key", realKey},
		{"bearer", connection.AuthBearer, "Authorization", "Bearer " + realKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got http.Header
			var gotPath, gotQuery, gotBody string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
				data, _ := io.ReadAll(r.Body)
				gotBody = string(data)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Set-Cookie", "a=b")
				w.Header().Set("Retry-After", "7")
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer upstream.Close()

			src := sourceFor(upstream.URL+"/base", connection.ProtocolAnthropicMessages, tc.auth)
			var records []aigateway.AuditRecord
			g := newGateway(t, src, testLimits(), func(_ context.Context, r aigateway.AuditRecord) { records = append(records, r) })

			req := request("/v1/messages", `{"model":"m"}`)
			req.RawQuery = "beta=true"
			req.Header.Set("X-Api-Key", "placeholder-from-client")
			req.Header.Set("Authorization", "Bearer placeholder-from-client")
			req.Header.Set("Proxy-Authorization", "Basic x")
			req.Header.Set("X-Evil", "1")
			req.Header.Set("Anthropic-Version", "2023-06-01")
			req.Header.Set("Anthropic-Beta", "client-beta")
			sink := &recSink{}
			require.Nil(t, failureOnly(g.Do(context.Background(), req, sink)))

			assert.Equal(t, "/base/v1/messages", gotPath)
			assert.Equal(t, "beta=true", gotQuery)
			assert.Equal(t, `{"model":"m"}`, gotBody)
			assert.Equal(t, "identity", got.Get("Accept-Encoding"))
			assert.Equal(t, "2023-06-01", got.Get("Anthropic-Version"))
			assert.Equal(t, "client-beta", got.Get("Anthropic-Beta"))
			assert.Empty(t, got.Get("X-Evil"), "a header outside the allow list does not reach the provider")
			assert.Empty(t, got.Get("Proxy-Authorization"))
			assert.NotContains(t, strings.Join(got.Values("X-Api-Key"), ","), "placeholder")
			assert.NotContains(t, strings.Join(got.Values("Authorization"), ","), "placeholder")
			assert.Equal(t, tc.wantHdr, got.Get(tc.wantKey))

			assert.Equal(t, http.StatusOK, sink.status)
			assert.Equal(t, `{"ok":true}`, sink.body())
			assert.Equal(t, "7", sink.header.Get("Retry-After"))
			assert.Empty(t, sink.header.Get("Set-Cookie"))

			require.Len(t, records, 1)
			r := records[0]
			assert.Equal(t, "messages", r.Route)
			assert.Equal(t, http.StatusOK, r.Status)
			assert.Equal(t, int64(len(`{"model":"m"}`)), r.RequestBytes)
			assert.Equal(t, "run-1", r.RunID)
			assert.NotContains(t, strings.Join([]string{r.Connection, r.Route, r.Method, r.StepName, r.DAGName}, " "), realKey)
		})
	}
}

func TestDo_UpstreamStatusIsNeverChanged(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.Header().Set("Anthropic-Ratelimit-Requests-Remaining", "0")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"x"}`))
		}))
		src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		g := newGateway(t, src, testLimits(), nil)
		sink := &recSink{}
		require.Nil(t, failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink)))
		assert.Equal(t, status, sink.status)
		assert.Equal(t, "30", sink.header.Get("Retry-After"))
		assert.Equal(t, "0", sink.header.Get("Anthropic-Ratelimit-Requests-Remaining"))
		upstream.Close()
	}
}

// echoKey answers 401 with an error text that quotes the given credential,
// split over two flushed writes so that a copy can span two chunks.
func echoKey(credential string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		half := len(credential) / 2
		_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+credential[:half])
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, credential[half:]+`."}}`)
	}
}

// Some providers quote the key in the text of an error. The client gets the
// text with the key masked, at the same length.
func TestDo_ErrorBodyHidesTheKey(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(echoKey(realKey))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, testLimits(), nil)
	sink := &recSink{}
	require.Nil(t, failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink)))

	assert.Equal(t, http.StatusUnauthorized, sink.status)
	assert.Equal(t, `{"error":{"message":"Incorrect API key provided: `+strings.Repeat("*", len(realKey))+`."}}`, sink.body())
}

func TestDo_RefusalsNeverCallTheProvider(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	good := func() *fakeSource {
		return sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	}
	withErr := func(err error) *fakeSource {
		src := good()
		src.readErr = err
		return src
	}

	tests := []struct {
		name   string
		src    *fakeSource
		mutate func(*aigateway.Request)
		want   aigateway.Reason
	}{
		{"reconnect", withErr(broker.ErrReconnectRequired), nil, aigateway.ReasonReconnectRequired},
		{"unknown", withErr(connection.ErrNotFound), nil, aigateway.ReasonConnectionUnknown},
		{"key missing", withErr(broker.ErrKeyMissing), nil, aigateway.ReasonKeyMissing},
		{"other path", good(), func(r *aigateway.Request) { r.Path = "/v1/complete" }, aigateway.ReasonPathNotAllowed},
		{"openai path on anthropic", good(), func(r *aigateway.Request) { r.Path = "/chat/completions" }, aigateway.ReasonPathNotAllowed},
		{"content-encoding", good(), func(r *aigateway.Request) { r.Header.Set("Content-Encoding", "gzip") }, aigateway.ReasonRequestNotAllowed},
		{"other method", good(), func(r *aigateway.Request) { r.Method = http.MethodGet }, aigateway.ReasonMethodNotAllowed},
		{"other query", good(), func(r *aigateway.Request) { r.RawQuery = "api_key=x" }, aigateway.ReasonPathNotAllowed},
		{"headers too large", good(), func(r *aigateway.Request) { r.Header.Set("User-Agent", strings.Repeat("a", 5000)) }, aigateway.ReasonRequestTooLarge},
		{"content-length too large", good(), func(r *aigateway.Request) { r.ContentLength = 2 << 20 }, aigateway.ReasonRequestTooLarge},
		{"body too large", good(), func(r *aigateway.Request) {
			r.ContentLength = -1
			r.Body = strings.NewReader(strings.Repeat("a", 1<<20+1))
		}, aigateway.ReasonRequestTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t, tc.src, testLimits(), nil)
			req := request("/v1/messages", `{}`)
			if tc.mutate != nil {
				tc.mutate(&req)
			}
			sink := &recSink{}
			failure := failureOnly(g.Do(context.Background(), req, sink))
			require.NotNil(t, failure)
			assert.Equal(t, tc.want, failure.Reason)
			assert.Zero(t, sink.status, "no head is sent")
			assert.NotContains(t, failure.Error(), realKey)
		})
	}
	assert.Zero(t, calls.Load(), "no refused request reaches the provider")
}

func TestDo_RedirectIsAnUpstreamError(t *testing.T) {
	t.Parallel()
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, testLimits(), nil)
	sink := &recSink{}
	failure := failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.Zero(t, elsewhere.Load(), "the redirect is not followed")
	assert.Zero(t, sink.status)
}

func TestDo_TLSVerificationIsOn(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	// The handshake fails at once on the unknown certificate; a short connect
	// timeout on a busy runner would report a timeout in its place.
	limits := testLimits()
	limits.ConnectTimeout = time.Minute
	limits.TotalTimeout = time.Minute
	g := newGateway(t, src, limits, nil)
	failure := failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.Contains(t, failure.Message, "certificate")
}

// The gateway reads no proxy variable of the environment: the call goes
// direct, and fails here without reaching the proxy.
func TestDo_IgnoresTheProxyEnv(t *testing.T) {
	var viaProxy atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { viaProxy.Add(1) }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	src := sourceFor("http://provider.invalid", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	failure := failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.Zero(t, viaProxy.Load())
}

// The gateway keeps no idle connection, so the transport never reads, nor
// logs, bytes that a provider sends after its answer: the client closes the
// connection once the answer is read.
func TestDo_ClosesConnection(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	closed := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			closed <- err
			return
		}
		defer func() { _ = c.Close() }()
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			closed <- err
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = br.ReadByte()
		closed <- err
	}()
	src := sourceFor("http://"+ln.Addr().String(), connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	sink := &recSink{}
	_, failure := newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), sink)
	require.Nil(t, failure)
	assert.Equal(t, "{}", sink.body())
	require.ErrorIs(t, <-closed, io.EOF, "the client closed the connection after the answer")
}

func TestDo_StreamsChunkByChunk(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: ping\ndata: 1\n\n")
		flusher.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: ping\ndata: 2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, testLimits(), nil)

	first := make(chan struct{})
	sink := &recSink{onChnk: func(n int) {
		if n == 1 {
			close(first)
		}
	}}
	done := make(chan *aigateway.Failure, 1)
	go func() { done <- failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink)) }()

	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("the first event did not arrive before the upstream finished")
	}
	select {
	case failure := <-done:
		t.Fatalf("the call ended before the upstream released the second event: %v", failure)
	default:
	}
	close(release)
	require.Nil(t, <-done)
	assert.Equal(t, "event: ping\ndata: 1\n\nevent: ping\ndata: 2\n\n", sink.body())
	assert.GreaterOrEqual(t, len(sink.chunks), 2)
}

// The audit record has the time of the first byte of the response. For a stream the
// first byte comes long before the end, so the two times show that the response
// streams. Each wait lies between the two times it separates, so a slow scheduler
// only widens the gaps.
func TestDo_AuditHasTheFirstByteTime(t *testing.T) {
	t.Parallel()
	const gap = 50 * time.Millisecond
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		time.Sleep(gap)
		_, _ = io.WriteString(w, "event: ping\ndata: 1\n\n")
		flusher.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: ping\ndata: 2\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	records := make(chan aigateway.AuditRecord, 1)
	g := newGateway(t, src, testLimits(), func(_ context.Context, r aigateway.AuditRecord) { records <- r })

	// The second event leaves only after the sink took the first one, and the sink
	// takes it slowly, so the response ends at least gap after the first byte.
	sink := &recSink{onChnk: func(n int) {
		switch n {
		case 1:
			close(release)
		case 2:
			time.Sleep(gap)
		}
	}}
	require.Nil(t, failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink)))
	record := <-records
	assert.GreaterOrEqual(t, record.FirstByteMs, gap.Milliseconds(), "the first byte comes after the upstream wait")
	assert.GreaterOrEqual(t, record.DurationMs-record.FirstByteMs, gap.Milliseconds(), "the response lasts past the first byte")
}

func TestDo_ResponseTooLargeCutsTheStream(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 100 {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 1024))
		}
	}))
	defer upstream.Close()
	limits := testLimits()
	limits.MaxResponseBytes = 10 * 1024
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, limits, nil)
	sink := &recSink{}
	failure := failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonResponseTooLarge, failure.Reason)
	assert.Equal(t, http.StatusOK, sink.status, "the head was sent before the cut")
	assert.LessOrEqual(t, len(sink.body()), 10*1024)
}

func TestDo_Timeouts(t *testing.T) {
	t.Parallel()

	t.Run("response header", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		defer upstream.Close()
		limits := testLimits()
		limits.ResponseHeaderTimeout = 200 * time.Millisecond
		src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		failure := failureOnly(newGateway(t, src, limits, nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
		require.NotNil(t, failure)
		assert.Equal(t, aigateway.ReasonUpstreamTimeout, failure.Reason)
	})

	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "data: 1\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		defer upstream.Close()
		limits := testLimits()
		limits.IdleTimeout = 300 * time.Millisecond
		src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		sink := &recSink{}
		start := time.Now()
		failure := failureOnly(newGateway(t, src, limits, nil).Do(context.Background(), request("/v1/messages", `{}`), sink))
		require.NotNil(t, failure)
		assert.Equal(t, aigateway.ReasonUpstreamTimeout, failure.Reason)
		assert.Equal(t, "data: 1\n\n", sink.body())
		assert.Less(t, time.Since(start), 3*time.Second)
	})

	t.Run("total", func(t *testing.T) {
		t.Parallel()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for range 50 {
				_, _ = io.WriteString(w, "data: tick\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}))
		defer upstream.Close()
		limits := testLimits()
		limits.TotalTimeout = 400 * time.Millisecond
		src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		failure := failureOnly(newGateway(t, src, limits, nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
		require.NotNil(t, failure)
		assert.Equal(t, aigateway.ReasonUpstreamTimeout, failure.Reason)
	})

	// A client that stops in the middle of its body holds a stream slot and its
	// buffer. The idle timeout and the total timeout also bound the read of the body.
	slowBody := func(t *testing.T, limits aigateway.Limits, feed func(*io.PipeWriter)) {
		t.Helper()
		var called atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { called.Add(1) }))
		defer upstream.Close()
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close() }()
		go feed(writer)
		req := request("/v1/messages", `{}`)
		req.ContentLength = -1
		req.Body = reader
		g := newGateway(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), limits, nil)
		start := time.Now()
		failure := failureOnly(g.Do(context.Background(), req, &recSink{}))
		require.NotNil(t, failure)
		assert.Equal(t, aigateway.ReasonUpstreamTimeout, failure.Reason)
		assert.Less(t, time.Since(start), 3*time.Second)
		assert.Zero(t, called.Load(), "no call goes to the upstream")
		assert.Zero(t, g.OpenStreams(), "the stream slot is free")
	}

	t.Run("request body idle", func(t *testing.T) {
		t.Parallel()
		limits := testLimits()
		limits.IdleTimeout = 300 * time.Millisecond
		slowBody(t, limits, func(w *io.PipeWriter) { _, _ = w.Write([]byte(`{"a":`)) })
	})

	t.Run("request body total", func(t *testing.T) {
		t.Parallel()
		limits := testLimits()
		limits.TotalTimeout = 400 * time.Millisecond
		slowBody(t, limits, func(w *io.PipeWriter) {
			for range 50 {
				if _, err := w.Write([]byte(" ")); err != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	})
}

func TestDo_UpstreamErrorHidesTheAddress(t *testing.T) {
	t.Parallel()
	src := sourceFor("http://"+nettest.RefusedAddr, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	failure := failureOnly(newGateway(t, src, testLimits(), nil).Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonUpstreamError, failure.Reason)
	assert.NotContains(t, failure.Error(), "127.0.0.1")
	assert.NotContains(t, failure.Error(), "dial")
}

// A body with more bytes than the request declared is refused before the
// provider is called.
func TestDo_BodyPastDeclaredLength(t *testing.T) {
	t.Parallel()
	var called atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called.Store(true) }))
	defer upstream.Close()
	g := newGateway(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(), nil)

	req := request("/v1/messages", `{"model":"m","max_tokens":1}`)
	req.ContentLength = 4
	failure := failureOnly(g.Do(context.Background(), req, &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonRequestTooLarge, failure.Reason)
	assert.Contains(t, failure.Error(), "more than the 4 bytes that it declared")
	assert.False(t, called.Load())
}

// The audit line of a canceled call holds the reason that the caller gives
// for the cancel.
func TestDo_AuditCancelReason(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer upstream.Close()
	records := make(chan aigateway.AuditRecord, 1)
	g := newGateway(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(),
		func(_ context.Context, record aigateway.AuditRecord) { records <- record })

	ctx, cancel := context.WithCancel(context.Background())
	req := request("/v1/messages", `{}`)
	req.CancelReason = func() aigateway.Reason { return aigateway.ReasonConnectionForbidden }
	done := make(chan *aigateway.Failure, 1)
	go func() { done <- failureOnly(g.Do(ctx, req, &recSink{})) }()
	await(t, started, done)
	cancel()
	require.Equal(t, aigateway.ReasonCanceled, (<-done).Reason)
	assert.Equal(t, aigateway.ReasonConnectionForbidden, (<-records).Reason)
}

func TestDo_CancelEndsTheUpstreamCall(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	upstreamDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		_, _ = io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, testLimits(), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *aigateway.Failure, 1)
	go func() { done <- failureOnly(g.Do(ctx, request("/v1/messages", `{}`), &recSink{})) }()
	await(t, started, done)
	cancel()
	failure := <-done
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonCanceled, failure.Reason)
	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the call to the provider kept running after the cancel")
	}
	assert.Zero(t, g.OpenStreams())
}

func TestDo_SlowClientSlowsTheUpstream(t *testing.T) {
	t.Parallel()
	// The sink blocks: the gateway must stop reading the upstream, not buffer it.
	var written atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := bytes.Repeat([]byte("y"), 64*1024)
		for {
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	limits := testLimits()
	limits.MaxResponseBytes = 1 << 30
	limits.IdleTimeout = 500 * time.Millisecond
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, limits, nil)

	block := make(chan struct{})
	sink := &blockingSink{block: block}
	failure := failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), sink))
	require.NotNil(t, failure)
	// The first chunk blocks until the idle timeout. The gateway reads no more.
	assert.Equal(t, aigateway.ReasonUpstreamTimeout, failure.Reason)
	assert.Less(t, written.Load(), int64(64<<20), "the upstream is not read without bound")
}

type blockingSink struct{ block chan struct{} }

func (s *blockingSink) Head(context.Context, int, http.Header) error { return nil }
func (s *blockingSink) Write(ctx context.Context, _ []byte) error {
	select {
	case <-s.block:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestDo_StreamLimits(t *testing.T) {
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
	limits.MaxStreamsPerRun = 1
	limits.MaxStreams = 2
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, limits, nil)

	opened := make(chan struct{}, 4)
	hold1 := &recSink{onChnk: func(int) { opened <- struct{}{} }}
	done := make(chan *aigateway.Failure, 3)
	run := func(attempt string, sink aigateway.ResponseSink) {
		req := request("/v1/messages", `{}`)
		req.AttemptKey = attempt
		done <- failureOnly(g.Do(context.Background(), req, sink))
	}
	go run("key-a", hold1)
	await(t, opened, done)

	second := &recSink{}
	req := request("/v1/messages", `{}`)
	req.AttemptKey = "key-a"
	failure := failureOnly(g.Do(context.Background(), req, second))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonTooManyStreams, failure.Reason, "one run has one stream")

	go run("key-b", &recSink{onChnk: func(int) { opened <- struct{}{} }})
	await(t, opened, done)
	req.AttemptKey = "key-c"
	failure = failureOnly(g.Do(context.Background(), req, &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonTooManyStreams, failure.Reason, "the gateway has two streams")

	close(hold)
	assert.Nil(t, <-done)
	assert.Nil(t, <-done)
	assert.Zero(t, g.OpenStreams())
}

// A rotated key applies to the next request, and a connection that loses
// its key fails it.
func TestDo_ReadsTheKeyForEachRequest(t *testing.T) {
	t.Parallel()
	var lastKey atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		lastKey.Store(r.Header.Get("X-Api-Key"))
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	src.key = "key-one"
	g := newGateway(t, src, testLimits(), nil)
	require.Nil(t, failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), &recSink{})))
	assert.Equal(t, "key-one", lastKey.Load())
	src.setKey("key-two")
	require.Nil(t, failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), &recSink{})))
	assert.Equal(t, "key-two", lastKey.Load())
	src.mu.Lock()
	src.readErr = broker.ErrReconnectRequired
	src.mu.Unlock()
	failure := failureOnly(g.Do(context.Background(), request("/v1/messages", `{}`), &recSink{}))
	require.NotNil(t, failure)
	assert.Equal(t, aigateway.ReasonReconnectRequired, failure.Reason)
}

func TestErrorBody(t *testing.T) {
	t.Parallel()
	_, body := aigateway.ErrorBody(connection.ProtocolAnthropicMessages, aigateway.Fail(aigateway.ReasonPathNotAllowed, "no"))
	assert.JSONEq(t, `{"type":"error","error":{"type":"dagu_relay_error","message":"path_not_allowed: no"}}`, string(body))
	_, body = aigateway.ErrorBody(connection.ProtocolOpenAIChat, aigateway.Fail(aigateway.ReasonPathNotAllowed, "no"))
	assert.JSONEq(t, `{"error":{"message":"path_not_allowed: no","type":"dagu_relay_error","code":"path_not_allowed"}}`, string(body))
}

// failureOnly returns the failure of a call of Do.
func failureOnly(_ aigateway.Reason, failure *aigateway.Failure) *aigateway.Failure {
	return failure
}

// await waits for signal. It fails the test at once when done gives the
// request's result first, since the signal can then never come, and after a
// deadline.
func await[T any](t *testing.T, signal <-chan T, done <-chan *aigateway.Failure) {
	t.Helper()
	select {
	case <-signal:
	case failure := <-done:
		t.Fatalf("the request ended before the signal: %v", failure)
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not come within 5s")
	}
}
