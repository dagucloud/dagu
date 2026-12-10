// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testKey = "dagu_bridge-test-key"
	// sessionRevision is a protocol revision with sessions.
	sessionRevision = "2025-11-25"
	testTimeout     = 10 * time.Second
)

// A client on a revision with sessions calls tools through the bridge and
// gets the notifications of the standalone event stream. The key reaches
// the server and nothing else.
func TestRelaysSessionRevision(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelay(t, server)
	changed := make(chan struct{}, 1)

	session := relay.connect(t, sessionRevision, changed)

	requireEcho(t, session, "hello")
	require.Equal(t, 1, server.sessions().seen)
	server.changeToolsUntil(t, changed)
	require.NoError(t, session.Close())
	require.NoError(t, relay.wait(t))
	assert.NotContains(t, relay.output.String(), testKey)
	assert.NotContains(t, relay.diagnostics.String(), testKey)
}

// A notification that the server sends right after the handshake reaches
// the client, although the standalone event stream is slow to open.
func TestOpensStreamBeforeReplying(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	server.streamDelay.Store(int64(200 * time.Millisecond))
	relay := startRelay(t, server)
	changed := make(chan struct{}, 1)
	session := relay.connect(t, sessionRevision, changed)
	// The reply shows that the server has the client's notifications/initialized.
	requireEcho(t, session, "hello")

	server.changeTools()

	select {
	case <-changed:
	case <-time.After(testTimeout):
		t.Fatal("the client got no notification")
	}
	require.NoError(t, session.Close())
	require.NoError(t, relay.wait(t))
}

// A client on the revision without sessions calls tools through the bridge,
// and gets notifications on its subscriptions/listen stream, which ends
// when the client cancels it.
func TestRelaysSessionlessRevision(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelay(t, server)
	changed := make(chan struct{}, 1)

	session := relay.connect(t, sessionlessRevision, changed)

	requireEcho(t, session, "hello")
	server.changeToolsUntil(t, changed)
	require.NoError(t, session.Close())
	require.NoError(t, relay.wait(t))
	require.Zero(t, server.sessions().seen)
}

// After a restart the server knows no session. The bridge opens a new one
// by replaying the client's handshake, which the client never sees and
// which completes in the new session, and sends the request once more. The
// event stream opens again.
func TestRenewsLostSession(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelay(t, server)
	changed := make(chan struct{}, 1)
	session := relay.connect(t, sessionRevision, changed)
	requireEcho(t, session, "before")

	server.restart()

	requireEcho(t, session, "after")
	server.changeToolsUntil(t, changed)
	require.NoError(t, session.Close())
	require.NoError(t, relay.wait(t))
	assert.Equal(t, 1, strings.Count(relay.output.String(), `"protocolVersion":"`+sessionRevision+`"`))
	// The restart lost the first session, which the bridge cannot end.
	assert.Equal(t, sessionCounts{seen: 2, initialized: 2, open: 1}, server.sessions())
}

// A call that starts while the bridge renews a session waits for the new
// session to be ready: its event stream open and its handshake complete.
func TestRenewalHidesSessionUntilReady(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelay(t, server)
	session := relay.connect(t, sessionRevision, make(chan struct{}, 1))
	requireEcho(t, session, "before")
	server.restart()
	server.streamDelay.Store(int64(300 * time.Millisecond))

	var calls sync.WaitGroup
	calls.Go(func() { requireEcho(t, session, "renews") })
	time.Sleep(100 * time.Millisecond)
	calls.Go(func() { requireEcho(t, session, "waits") })
	calls.Wait()

	require.Zero(t, server.sessions().early)
	require.NoError(t, session.Close())
	require.NoError(t, relay.wait(t))
}

// While no server runs, each request gets an error and the bridge keeps
// running, so the client works again once the server is back.
func TestReportsUndeliveredRequest(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelay(t, server)
	lines := relay.lines(t)
	relay.send(t, initializeRequest(1))
	require.Contains(t, lines.next(t), `"result"`)
	relay.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	server.stop()
	relay.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Dagu is not running"}}`, lines.next(t))

	server.restart()
	relay.send(t, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	reply := lines.next(t)
	require.Contains(t, reply, `"id":3`)
	require.Contains(t, reply, `"echo"`)
	require.NoError(t, relay.close(t))
}

// A server that refuses the key answers without a JSON-RPC reply, which the
// client gets as an error.
func TestReportsRefusedKey(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	relay := startRelayWithKey(t, server, "dagu_other-key")
	lines := relay.lines(t)

	relay.send(t, initializeRequest(1))

	require.JSONEq(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Dagu answered 401 Unauthorized"}}`, lines.next(t))
	require.NoError(t, relay.close(t))
}

// When its input ends, the bridge waits for the replies the client waits
// for, and ends the session.
func TestEndsWithInput(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	var output lockedBuffer
	input := strings.Join([]string{
		initializeRequest(1),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"last"}}}`,
	}, "\n")

	err := Run(t.Context(), Options{
		APIKey:      testKey,
		Locator:     server,
		In:          strings.NewReader(input),
		Out:         &output,
		Diagnostics: io.Discard,
	})

	require.NoError(t, err)
	require.Contains(t, output.String(), `"text":"last"`)
	require.Equal(t, sessionCounts{seen: 1, initialized: 1}, server.sessions())
}

// A signal ends the bridge while it waits, after its input ended, for the
// reply to a call that runs on. The bridge still ends its session.
func TestStopsWhileWaitingForReply(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	ctx, stop := context.WithCancel(t.Context())
	input := strings.Join([]string{
		initializeRequest(1),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"block","arguments":{}}}`,
	}, "\n")
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{APIKey: testKey, Locator: server, In: strings.NewReader(input), Out: io.Discard, Diagnostics: io.Discard})
	}()
	select {
	case <-server.blocked:
	case <-time.After(testTimeout):
		t.Fatal("the call did not start")
	}

	stop()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(testTimeout):
		t.Fatal("the bridge kept waiting for the reply")
	}
	require.Zero(t, server.sessions().open)
}

func requireEcho(t *testing.T, session *mcpsdk.ClientSession, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "echo", Arguments: map[string]any{"text": text}})
	require.NoError(t, err)
	require.Len(t, result.Content, 1)
	require.Equal(t, text, result.Content[0].(*mcpsdk.TextContent).Text)
}

func initializeRequest(id int) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`, id, sessionRevision)
}

// testServer is an MCP server that routes the protocol revisions as the MCP
// endpoint of Dagu does, and that a test can stop and restart.
type testServer struct {
	http    *httptest.Server
	handler atomic.Pointer[http.Handler]
	mcp     atomic.Pointer[mcpsdk.Server]
	down    atomic.Bool
	tools   atomic.Int64
	// streamDelay delays each standalone event stream before it opens.
	streamDelay atomic.Int64
	// blocked receives when a call of the tool block starts; the call runs
	// until its context ends or the test ends.
	blocked chan struct{}
	release chan struct{}

	mu sync.Mutex
	// seen are the sessions that requests went in, initialized the ones
	// that got notifications/initialized, and ended the ones that a client
	// ended. early counts the messages that went in a session before its
	// notifications/initialized.
	seen        map[string]bool
	initialized map[string]bool
	ended       map[string]bool
	early       int
}

// sessionCounts counts the sessions of a test server.
type sessionCounts struct {
	seen, initialized, open, early int
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	s := &testServer{
		blocked:     make(chan struct{}, 1),
		release:     make(chan struct{}),
		seen:        make(map[string]bool),
		initialized: make(map[string]bool),
		ended:       make(map[string]bool),
	}
	s.restart()
	s.http = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	t.Cleanup(s.http.Close)
	// Close waits for the calls in flight.
	t.Cleanup(func() { close(s.release) })
	return s
}

// Locate implements Locator.
func (s *testServer) Locate(context.Context) (*Server, error) {
	if s.down.Load() {
		return nil, errors.New("the test server is down")
	}
	return &Server{Endpoint: s.http.URL + "/mcp", Client: s.http.Client()}, nil
}

func (s *testServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if s.down.Load() {
		// A server that stopped drops the connection.
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet {
		time.Sleep(time.Duration(s.streamDelay.Load()))
	}
	if session := r.Header.Get(sessionIDHeader); session != "" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.mu.Lock()
		s.seen[session] = true
		switch {
		case parseMessage(body).method == methodInitialized:
			s.initialized[session] = true
		case r.Method == http.MethodPost && !s.initialized[session]:
			s.early++
		}
		if r.Method == http.MethodDelete {
			s.ended[session] = true
		}
		s.mu.Unlock()
	}
	(*s.handler.Load()).ServeHTTP(w, r)
}

func (s *testServer) sessions() sessionCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sessionCounts{seen: len(s.seen), initialized: len(s.initialized), open: len(s.seen) - len(s.ended), early: s.early}
}

// stop makes the server drop each connection, and the locator find none.
func (s *testServer) stop() {
	s.down.Store(true)
}

// restart replaces the server with a new one, which knows no session.
func (s *testServer) restart() {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "echo"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in struct {
			Text string `json:"text"`
		}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: in.Text}}}, nil, nil
		})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "block"},
		func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			s.blocked <- struct{}{}
			select {
			case <-ctx.Done():
			case <-s.release:
			}
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	sessions := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{JSONResponse: true},
	)
	sessionless := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, PropagateRequestCancellation: true},
	)
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(protocolVersionHeader) >= sessionlessRevision {
			sessionless.ServeHTTP(w, r)
			return
		}
		sessions.ServeHTTP(w, r)
	})
	s.mcp.Store(server)
	s.handler.Store(&handler)
	s.down.Store(false)
}

// changeToolsUntil adds tools until the client reports, on changed, that
// the tools changed. A notification is lost while the stream that carries it
// is still opening, so one is sent until one arrives.
func (s *testServer) changeToolsUntil(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		s.changeTools()
		select {
		case <-changed:
			return
		case <-deadline:
			t.Fatal("the client got no notification")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// changeTools adds a tool, which the server notifies its clients of.
func (s *testServer) changeTools() {
	name := fmt.Sprintf("tool%d", s.tools.Add(1))
	s.mcp.Load().AddTool(&mcpsdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			return &mcpsdk.CallToolResult{}, nil
		})
}

// relay is a bridge that a test runs between a client and a server.
type relay struct {
	in          *io.PipeWriter
	out         *io.PipeReader
	output      *lockedBuffer
	diagnostics *lockedBuffer
	done        chan error
}

func startRelay(t *testing.T, locator Locator) *relay {
	t.Helper()
	return startRelayWithKey(t, locator, testKey)
}

func startRelayWithKey(t *testing.T, locator Locator, key string) *relay {
	t.Helper()
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	r := &relay{in: inWriter, out: outReader, output: &lockedBuffer{}, diagnostics: &lockedBuffer{}, done: make(chan error, 1)}
	go func() {
		err := Run(context.WithoutCancel(t.Context()), Options{
			APIKey:      key,
			Locator:     locator,
			In:          inReader,
			Out:         io.MultiWriter(outWriter, r.output),
			Diagnostics: r.diagnostics,
		})
		_ = outWriter.Close()
		r.done <- err
	}()
	t.Cleanup(func() {
		_ = inWriter.Close()
		_ = outReader.Close()
	})
	return r
}

// connect connects an MCP client on revision through the relay. The client
// reports on changed when the tools change.
func (r *relay) connect(t *testing.T, revision string, changed chan<- struct{}) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, &mcpsdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcpsdk.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	session, err := client.Connect(ctx, &mcpsdk.IOTransport{Reader: r.out, Writer: r.in}, &mcpsdk.ClientSessionOptions{ProtocolVersion: revision})
	require.NoError(t, err)
	require.Equal(t, revision, session.InitializeResult().ProtocolVersion)
	return session
}

func (r *relay) send(t *testing.T, line string) {
	t.Helper()
	_, err := io.WriteString(r.in, line+"\n")
	require.NoError(t, err)
}

// close ends the input of the bridge and waits for it.
func (r *relay) close(t *testing.T) error {
	t.Helper()
	require.NoError(t, r.in.Close())
	return r.wait(t)
}

func (r *relay) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(testTimeout):
		t.Fatal("the bridge did not end")
		return nil
	}
}

// lines returns the lines the bridge writes to the client.
func (r *relay) lines(t *testing.T) lineReader {
	t.Helper()
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r.out)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	return lines
}

type lineReader <-chan string

func (l lineReader) next(t *testing.T) string {
	t.Helper()
	select {
	case line, ok := <-l:
		require.True(t, ok, "the bridge wrote no line")
		require.True(t, json.Valid([]byte(line)), line)
		return line
	case <-time.After(testTimeout):
		t.Fatal("the bridge wrote no line")
		return ""
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
