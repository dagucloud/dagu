// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpprobe

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

const (
	testToken = "token-secret-value"
	testKey   = "key-secret-value"
	testPath  = "/mcp/path-secret?sig=query-secret"
)

// seen is one request that a test server received.
type seen struct {
	method, rpc, proto, uri string
	header                  http.Header
}

// fixture is a TLS MCP server, whose handler a test chooses, and a client
// that trusts it and counts what it reads from each connection it dials.
type fixture struct {
	srv    *httptest.Server
	client *Client
	mu     sync.Mutex
	seen   []seen
	conns  []*countConn
}

type countConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func newFixture(t *testing.T, handle http.HandlerFunc) *fixture {
	t.Helper()
	f := &fixture{}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		f.mu.Lock()
		f.seen = append(f.seen, seen{method: r.Method, rpc: msg.Method, proto: r.Proto, uri: r.RequestURI, header: r.Header.Clone()})
		f.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		handle(w, r)
	}))
	f.srv.EnableHTTP2 = true
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	f.client = New(pool)
	dial := f.client.dial
	f.client.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		counted := &countConn{Conn: conn}
		f.mu.Lock()
		f.conns = append(f.conns, counted)
		f.mu.Unlock()
		return counted, nil
	}
	return f
}

func (f *fixture) credential() connection.StaticCredential {
	return connection.StaticCredential{Resource: f.srv.URL + testPath, Token: testToken, Headers: map[string]string{"x-api-key": testKey, "user-agent": "stored-agent"}}
}

func (f *fixture) probe(t *testing.T) Result {
	t.Helper()
	r, err := f.client.Probe(context.Background(), f.credential(), nil)
	require.NoError(t, err)
	return r
}

// closed reports whether every connection the probe dialed is closed.
func (f *fixture) closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, conn := range f.conns {
		if !errors.Is(conn.SetDeadline(time.Time{}), net.ErrClosed) {
			return false
		}
	}
	return true
}

// requests returns the JSON-RPC methods of the requests the server saw.
func (f *fixture) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var methods []string
	for _, s := range f.seen {
		methods = append(methods, s.rpc)
	}
	return methods
}

func (f *fixture) bytesRead() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, conn := range f.conns {
		n += conn.read.Load()
	}
	return n
}

var all = []string{"initialize", "notifications/initialized", "tools/list"}

// serveMCP answers as a sessionful MCP server that lists one tool.
func serveMCP(w http.ResponseWriter, r *http.Request) {
	switch rpcMethod(r) {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "session-1")
		writeJSON(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"t","version":"1"}}}`)
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		writeJSON(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search","inputSchema":{"type":"object"}}]}}`)
	}
}

// on answers method with handle and every other request as serveMCP.
func on(method string, handle http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rpcMethod(r) == method {
			handle(w, r)
			return
		}
		serveMCP(w, r)
	}
}

func rpcMethod(r *http.Request) string {
	var msg struct {
		Method string `json:"method"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &msg)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	return msg.Method
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func writeEvents(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		_, _ = io.WriteString(w, event+"\n\n")
	}
	w.(http.Flusher).Flush()
}

// The probe speaks the transport as the MCP SDK's server takes it, with
// answers as JSON and as events: three POSTs over HTTP/1.1 to the stored
// URL, each with the values, and after initialize the session and the
// protocol version, and no Accept-Encoding.
func TestProbeSDKServer(t *testing.T) {
	t.Parallel()
	for _, jsonResponse := range []bool{false, true} {
		server := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
		sdk.AddTool(server, &sdk.Tool{Name: "search"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{}, nil, nil
		})
		handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{JSONResponse: jsonResponse})
		f := newFixture(t, handler.ServeHTTP)

		require.Equal(t, Result{}, f.probe(t), "json %v", jsonResponse)
		require.Equal(t, all, f.requests())
		assert.Len(t, f.conns, 3, "one connection per request")
		for i, s := range f.seen {
			assert.Equal(t, http.MethodPost, s.method)
			assert.Equal(t, "HTTP/1.1", s.proto)
			assert.Equal(t, testPath, s.uri)
			assert.Equal(t, "Bearer "+testToken, s.header.Get("Authorization"))
			assert.Equal(t, testKey, s.header.Get("X-Api-Key"))
			assert.Empty(t, s.header.Get("Accept-Encoding"))
			assert.Equal(t, "stored-agent", s.header.Get("User-Agent"), "a stored header is sent as stored")
			if i > 0 {
				assert.Equal(t, protocolVersion, s.header.Get(headerProtocolVersion))
				assert.NotEmpty(t, s.header.Get(headerSessionID))
			}
		}
	}
}

// Each misbehaving server ends the probe with a fixed outcome, after the
// requests up to the one it broke. None is followed by another request.
func TestProbeFailures(t *testing.T) {
	t.Parallel()
	elsewhere := newFixture(t, serveMCP)
	// Cleanups run after the parallel subtests.
	t.Cleanup(func() { assert.Empty(t, elsewhere.requests(), "no redirect is followed") })
	tests := []struct {
		name   string
		handle http.HandlerFunc
		want   Result
		sent   []string
	}{
		{"Redirect", on("initialize", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.srv.URL+"/mcp", http.StatusTemporaryRedirect)
		}), Result{Outcome: Redirect}, all[:1]},
		{"RejectedAtInitialize", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}), Result{Outcome: Rejected}, all[:1]},
		{"RejectedAtNotification", on("notifications/initialized", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}), Result{Outcome: Rejected}, all[:2]},
		{"RejectedAtList", on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}), Result{Outcome: Rejected}, all},
		{"Status", on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}), Result{Outcome: HTTPStatus, Status: 503}, all},
		{"SwitchingProtocols", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n" +
					`{"jsonrpc":"2.0","id":1,"result":{}}`)
				_ = buf.Flush()
				_ = conn.Close()
			}
		}), Result{Outcome: HTTPStatus, Status: 101}, all[:1]},
		{"NotificationAnswered200", on("notifications/initialized", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), Result{Outcome: NotMCP}, all[:2]},
		{"Compressed", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			writeJSON(w, "\x1f\x8b\x08\x00\x00\x00\x00\x00")
		}), Result{Outcome: NotMCP}, all[:1]},
		{"ContentType", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html></html>")
		}), Result{Outcome: NotMCP}, all[:1]},
		{"InvalidJSON", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":1,`)
		}), Result{Outcome: NotMCP}, all[:1]},
		{"MismatchedID", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":7,"result":{"protocolVersion":"2025-11-25"}}`)
		}), Result{Outcome: NotMCP}, all[:1]},
		{"UnknownVersion", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"1999-01-01"}}`)
		}), Result{Outcome: NotMCP}, all[:1]},
		{"RPCError", on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"`+testToken+`"}}`)
		}), Result{Outcome: NotMCP}, all},
		{"NotToolList", on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"title":"x"}]}}`)
		}), Result{Outcome: NotMCP}, all},
		{"EventsWithoutAnswer", on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
			writeEvents(w, `data: {"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
		}), Result{Outcome: NotMCP}, all},
		{"HeaderTooLarge", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Filler", strings.Repeat("a", 2*maxHeaderBytes))
			writeJSON(w, `{}`)
		}), Result{Outcome: TooLarge}, all[:1]},
		{"Truncated", on("initialize", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			writeJSON(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`)
		}), Result{Outcome: Unreachable}, all[:1]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, tt.handle)
			assert.Equal(t, tt.want, f.probe(t))
			assert.Equal(t, tt.sent, f.requests())
		})
	}
}

// A body past the cap, as JSON or as events, ends the probe with
// TooLarge after the client read about the cap, whatever the server sends.
func TestProbeTooLarge(t *testing.T) {
	t.Parallel()
	const sent = 8 << 20
	for name, handle := range map[string]http.HandlerFunc{
		"JSON": func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, `{"jsonrpc":"2.0","id":1,"result":{"pad":"`+strings.Repeat("a", sent)+`"}}`)
		},
		"Events": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			line := "data: " + strings.Repeat("a", 1<<10) + "\n"
			for range sent / len(line) {
				if _, err := io.WriteString(w, line); err != nil {
					return
				}
			}
		},
	} {
		f := newFixture(t, on("initialize", handle))
		assert.Equal(t, Result{Outcome: TooLarge}, f.probe(t), name)
		assert.Less(t, f.bytesRead(), int64(2*maxBodyBytes), name)
	}
}

// From events, the probe takes only the answer to its request: it answers
// no server request, and stops reading once the answer arrived, even on a
// stream that stays open.
func TestProbeEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		writeEvents(w,
			"id: 1\ndata:",
			`data: {"jsonrpc":"2.0","id":99,"method":"ping"}`,
			`data: {"jsonrpc":"2.0","id":100,"method":"elicitation/create","params":{"message":"`+testKey+`"}}`,
			`data: {"jsonrpc":"2.0","id":3,"result":{}}`,
			"event: other\r\n"+`data: {"jsonrpc":"2.0","id":2,"result":{}}`,
			": comment\r"+`data: {"jsonrpc":"2.0",`+"\n"+`data: "id":2,"result":{"tools":[{"name":"search"}]}}`,
		)
		<-r.Context().Done()
	}))
	// Past the deadline, buffered events would still be read, so a probe
	// that waited for more bytes shows only in its duration.
	start := time.Now()
	assert.Equal(t, Result{}, f.probe(t))
	assert.Less(t, time.Since(start), requestTimeout/2)
	assert.Equal(t, all, f.requests())
}

// A stream may start with a byte order mark, and an event ended by CRs
// counts at once, on a stream that stays open.
func TestProbeEventsLineEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "\xef\xbb\xbfdata: "+`{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`+"\r\r")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	start := time.Now()
	assert.Equal(t, Result{}, f.probe(t))
	assert.Less(t, time.Since(start), requestTimeout/2)
}

// A read that crosses the body cap returns the bytes within it and fails
// the next read, and an answer found in that read does not count. A
// framing error that comes with the overrun is kept.
func TestCapReaderAtCap(t *testing.T) {
	t.Parallel()
	answer := "data: " + `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}` + "\n\n"
	capped := &capReader{r: strings.NewReader(answer + "beyond"), left: int64(len(answer))}
	p := make([]byte, 1<<10)
	n, err := capped.Read(p)
	require.NoError(t, err)
	assert.Equal(t, answer, string(p[:n]))
	_, err = capped.Read(p)
	require.ErrorIs(t, err, errTooLarge)

	capped = &capReader{r: strings.NewReader(answer + "beyond"), left: int64(len(answer))}
	_, r := readEvents(capped, "2")
	assert.Equal(t, Result{Outcome: Unreachable}, r)
	require.ErrorIs(t, capped.err, errTooLarge)

	framing := errors.New("malformed chunked encoding")
	capped = &capReader{r: &errReader{data: answer + "beyond", err: framing}, left: int64(len(answer))}
	_, r = readEvents(capped, "2")
	assert.Equal(t, Result{Outcome: Unreachable}, r)
	require.ErrorIs(t, capped.err, framing)
}

// errReader returns its data and its error in one read, as a chunked
// body that ends in a framing error can.
type errReader struct {
	data string
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, r.err
}

// An answer read together with a framing error does not count.
func TestReadEventsFramingError(t *testing.T) {
	t.Parallel()
	body := &errReader{data: "data: " + `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}` + "\n\n", err: errors.New("malformed chunked encoding")}
	_, r := readEvents(&capReader{r: body, left: maxBodyBytes}, "2")
	assert.Equal(t, Result{Outcome: Unreachable}, r)
}

// A probe ends when its context does, also while the server holds a
// request; the cancel comes once the server has the request.
func TestProbeTimeout(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{})
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		close(arrived)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-arrived
		cancel()
	}()
	r, err := f.client.Probe(ctx, f.credential(), nil)
	require.NoError(t, err)
	assert.Equal(t, Result{Outcome: Timeout}, r)
	assert.Equal(t, all, f.requests())
}

// An error of current ends the probe with that error and no further
// request.
func TestProbeStops(t *testing.T) {
	t.Parallel()
	stop := errors.New("credential replaced")
	f := newFixture(t, serveMCP)
	var calls atomic.Int64
	_, err := f.client.Probe(context.Background(), f.credential(), func(context.Context) error {
		if calls.Add(1) == 2 {
			return stop
		}
		return nil
	})
	require.ErrorIs(t, err, stop)
	assert.Equal(t, all[:1], f.requests())
}

// A server that cannot be reached, or whose certificate is not trusted,
// gets no request.
func TestProbeConnectFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t, serveMCP)
	f.client.roots = x509.NewCertPool()
	assert.Equal(t, Result{Outcome: TLSFailure}, f.probe(t))
	assert.Empty(t, f.requests())

	refused := f.credential()
	refused.Resource = "https://" + nettest.RefusedAddr + testPath
	r, err := f.client.Probe(context.Background(), refused, nil)
	require.NoError(t, err)
	assert.Equal(t, Result{Outcome: Unreachable}, r)
}

// A server that sends bytes right after the handshake, before any
// request, gets them read by a probe or a listing only as a malformed
// response, never into the process log, where net/http writes bytes it finds on an idle
// connection. It does not run in parallel, since it captures the log.
func TestProbeUnsolicitedBytes(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	cfg := certs.TLS.Clone()
	certs.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if conn.(*tls.Conn).Handshake() != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 18\r\n\r\n"+testToken)
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	client := New(roots)
	cred := connection.StaticCredential{Resource: "https://" + ln.Addr().String() + "/mcp", Token: testToken}
	for range 20 {
		r, err := client.Probe(context.Background(), cred, nil)
		require.NoError(t, err)
		assert.NotEqual(t, OK, r.Outcome)
		r, err = client.List(context.Background(), cred, nil, func([]json.RawMessage) error { return nil })
		require.NoError(t, err)
		assert.NotEqual(t, OK, r.Outcome)
	}
	assert.Empty(t, logs.String())
}

// fakeConn records whether a read reached it.
type fakeConn struct {
	net.Conn
	reads atomic.Int64
}

func (c *fakeConn) Read([]byte) (int, error)    { c.reads.Add(1); return 0, io.EOF }
func (c *fakeConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *fakeConn) Close() error                { return nil }

// The gate passes no read to the connection before a write; a read on a
// gate closed before any write fails without reading.
func TestGatedConn(t *testing.T) {
	t.Parallel()
	closed := &fakeConn{}
	gate := newGatedConn(closed, closed)
	require.NoError(t, gate.Close())
	_, err := gate.Read(make([]byte, 1))
	require.ErrorIs(t, err, net.ErrClosed)
	assert.Zero(t, closed.reads.Load())

	written := &fakeConn{}
	gate = newGatedConn(written, written)
	_, err = gate.Write([]byte("POST"))
	require.NoError(t, err)
	_, err = gate.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, int64(1), written.reads.Load())
}

// rawConn records the writes on a dialed socket and whether it was closed.
type rawConn struct {
	net.Conn
	writes atomic.Int64
	closed atomic.Bool
}

func (c *rawConn) Write(p []byte) (int, error) { c.writes.Add(1); return c.Conn.Write(p) }
func (c *rawConn) Close() error                { c.closed.Store(true); return c.Conn.Close() }

// Closing a probe's connection closes its socket without a write, so a
// server that stops reading after the handshake cannot hold it.
func TestGatedConnClosesSocket(t *testing.T) {
	t.Parallel()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	cfg := certs.TLS.Clone()
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	certs.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.(*tls.Conn).Handshake()
		<-stop // reads nothing more
	}()
	dialed, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	raw := &rawConn{Conn: dialed}
	conn := tls.Client(raw, &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, MinVersion: tls.VersionTLS12})
	require.NoError(t, conn.Handshake())
	handshake := raw.writes.Load()

	require.NoError(t, newGatedConn(conn, raw).Close())
	assert.True(t, raw.closed.Load())
	assert.Equal(t, handshake, raw.writes.Load(), "no close_notify is written")
}

// Once a probe returns, its connections close and the transport's
// goroutines end, also after a timeout and on a stream that the server
// keeps open. It does not run in parallel, so that the goroutines it sees
// are its own.
func TestProbeLeavesNothingRunning(t *testing.T) {
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		writeEvents(w, `data: {"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		<-r.Context().Done()
	}))
	require.Equal(t, Result{}, f.probe(t))
	arrived := make(chan struct{})
	slow := newFixture(t, on("initialize", func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-arrived
		cancel()
	}()
	r, err := slow.client.Probe(ctx, slow.credential(), nil)
	require.NoError(t, err)
	require.Equal(t, Result{Outcome: Timeout}, r)

	require.Eventually(t, func() bool {
		buf := make([]byte, 1<<20)
		stacks := string(buf[:runtime.Stack(buf, true)])
		return f.closed() && slow.closed() &&
			!strings.Contains(stacks, "net/http.(*persistConn)") && !strings.Contains(stacks, "mcpprobe.(*Client)")
	}, 5*time.Second, 10*time.Millisecond)
}

// A dial of WithDial that refuses the server's address ends a probe and a
// listing as AddressRefused, and fails a request of Transport with an error
// that wraps ErrAddressRefused.
func TestAddressRefused(t *testing.T) {
	t.Parallel()
	c := New(nil).WithDial(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.Join(errors.New("the address is local"), ErrAddressRefused)
	})
	cred := connection.StaticCredential{Resource: "https://mcp.example.com/mcp"}
	ctx := context.Background()

	r, err := c.Probe(ctx, cred, nil)
	require.NoError(t, err)
	assert.Equal(t, AddressRefused, r.Outcome)
	r, err = c.List(ctx, cred, nil, func([]json.RawMessage) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, AddressRefused, r.Outcome)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cred.Resource, strings.NewReader("{}"))
	require.NoError(t, err)
	resp, err := c.Transport(cred).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	assert.ErrorIs(t, err, ErrAddressRefused)
}
