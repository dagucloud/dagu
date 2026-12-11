// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpprobe

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	f.client.proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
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

// probe runs a probe and checks that every connection it dialed is closed
// when it returns.
func (f *fixture) probe(t *testing.T) Result {
	t.Helper()
	r := f.client.Probe(context.Background(), f.credential(), nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, conn := range f.conns {
		assert.ErrorIs(t, conn.SetDeadline(time.Time{}), net.ErrClosed)
	}
	return r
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

// An answer that ends at the body cap counts, even when more bytes follow
// in the same read.
func TestProbeAnswerAtCap(t *testing.T) {
	t.Parallel()
	answer := "data: " + `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}` + "\n\n"
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		pad := ":" + strings.Repeat("a", maxBodyBytes-len(answer)-2) + "\n"
		_, _ = io.WriteString(w, pad+answer+strings.Repeat("b", 4<<10))
	}))
	assert.Equal(t, Result{}, f.probe(t))
}

// A server that does not answer ends the probe at the request deadline,
// with its connection closed. Interim responses are skipped.
func TestProbeTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		<-r.Context().Done()
	}))
	f.client.requestTimeout = 200 * time.Millisecond
	assert.Equal(t, Result{Outcome: Timeout}, f.probe(t))
	assert.Equal(t, all, f.requests())
}

// A credential that is no longer stored is not sent again, also when it
// was replaced while the connection was being opened.
func TestProbeSuperseded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, serveMCP)
	var calls atomic.Int64
	r := f.client.Probe(context.Background(), f.credential(), func(context.Context) bool { return calls.Add(1) == 1 })
	assert.Equal(t, Result{Outcome: Superseded}, r)
	assert.Equal(t, all[:1], f.requests())

	replaced := newFixture(t, serveMCP)
	r = replaced.client.Probe(context.Background(), replaced.credential(), func(context.Context) bool { return false })
	assert.Equal(t, Result{Outcome: Superseded}, r)
	assert.Len(t, replaced.conns, 1, "the connection was opened")
	assert.Empty(t, replaced.requests())
}

// A server that cannot be reached, or whose certificate is not trusted,
// gets no request.
func TestProbeConnectFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t, serveMCP)
	f.client.roots = x509.NewCertPool()
	assert.Equal(t, Result{Outcome: TLSFailure}, f.probe(t))
	assert.Empty(t, f.requests())

	closed := newFixture(t, serveMCP)
	closed.srv.Close()
	assert.Equal(t, Result{Outcome: Unreachable}, closed.probe(t))
}

// Through the environment's proxy, the probe tunnels to the server.
func TestProbeProxy(t *testing.T) {
	t.Parallel()
	f := newFixture(t, serveMCP)
	var tunnels []string
	var mu sync.Mutex
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tunnels = append(tunnels, r.Method+" "+r.Host)
		mu.Unlock()
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = upstream.Close() }()
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(upstream, buf) }()
		_, _ = io.Copy(conn, upstream)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	f.client.proxy = func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	assert.Equal(t, Result{}, f.probe(t))
	assert.Equal(t, all, f.requests())
	host := strings.TrimPrefix(f.srv.URL, "https://")
	assert.Equal(t, []string{"CONNECT " + host, "CONNECT " + host, "CONNECT " + host}, tunnels)
}

// No goroutine of a probe runs after it returns, neither of the probe nor
// of net/http's client transport, also after a timeout and on a stream
// that the server keeps open. It does not run in parallel, so that the
// goroutines it sees are its own.
func TestProbeLeavesNothingRunning(t *testing.T) {
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		writeEvents(w, `data: {"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		<-r.Context().Done()
	}))
	require.Equal(t, Result{}, f.probe(t))
	slow := newFixture(t, on("initialize", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	slow.client.requestTimeout = 100 * time.Millisecond
	require.Equal(t, Result{Outcome: Timeout}, slow.probe(t))

	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	for _, frame := range []string{"mcpprobe.(*Client)", "mcpprobe.(*session)", "mcpprobe.watch", "net/http.(*persistConn)", "net/http.(*Transport)"} {
		assert.NotContains(t, stacks, frame)
	}
}
