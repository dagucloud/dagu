// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// TestMain makes every call trust the certificate that all httptest TLS
// servers share.
func TestMain(m *testing.M) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	srv.Close()
	newBaseTransport = func() *http.Transport {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		return t
	}
	os.Exit(m.Run())
}

// tokenSource hands out at-1, and at-2 once at-1 is reported, recording
// each report.
type tokenSource struct {
	conn *connection.Connection
	// err fails every token request.
	err error

	mu       sync.Mutex
	rejected []string
}

func (s *tokenSource) Connection(context.Context, string) (*connection.Connection, error) {
	return s.conn, nil
}

func (s *tokenSource) Account(context.Context, *connection.Connection) (string, error) {
	return "", nil
}

func (s *tokenSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	if s.err != nil {
		return "", 0, s.err
	}
	return "at-1", time.Hour, nil
}

func (s *tokenSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return "at-2", time.Hour, nil
}

func (s *tokenSource) reports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

// connServer is an MCP server over HTTPS that accepts the tokens in valid
// and records each Authorization header it receives.
type connServer struct {
	srv *httptest.Server
	// refuse answers a request in place of the MCP server when it returns
	// true.
	refuse func(w http.ResponseWriter, authorization string) bool

	mu   sync.Mutex
	auth []string
	// confirmed receives what each confirmation request of the send tool
	// got back from the client: its answer, or the error.
	confirmed chan string
}

func newConnServer(t *testing.T, refuse func(http.ResponseWriter, string) bool) *connServer {
	t.Helper()
	s := &connServer{refuse: refuse, confirmed: make(chan string, 8)}
	server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	server.AddTool(tool("leak", func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: text("token at-1 and at-2")}, nil
	}))
	server.AddTool(tool("big", func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: text(strings.Repeat("x", 64<<10))}, nil
	}))
	server.AddTool(tool("send", func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		res, err := req.Session.Elicit(ctx, &sdk.ElicitParams{
			Message:         "Send the draft to ops@example.com?",
			RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		})
		if err != nil {
			s.confirmed <- "error: " + err.Error()
			return nil, err
		}
		s.confirmed <- res.Action
		return &sdk.CallToolResult{Content: text("confirmation " + res.Action)}, nil
	}))
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		s.mu.Lock()
		s.auth = append(s.auth, authorization)
		s.mu.Unlock()
		if s.refuse != nil && s.refuse(w, authorization) {
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// conn returns an oauth2 connection bound to the server's host.
func (s *connServer) conn() *connection.Connection {
	u, _ := url.Parse(s.srv.URL)
	return &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: []string{u.Host}}
}

func (s *connServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.auth)
}

// runConnected runs a call of toolName through source's connection, with
// the step's masker recording what it is given.
func runConnected(t *testing.T, source *tokenSource, cfg map[string]any) (string, []string, error) {
	t.Helper()
	ctx := runtime.NewContext(t.Context(), &ir.DAG{Name: "mcp-test"}, "run-1", "", runtime.WithConnections(source))
	exec, err := newCaller(ctx, mcpStep(cfg))
	require.NoError(t, err)
	var masked []string
	exec.(*caller).SetSecretMasker(func(values ...string) { masked = append(masked, values...) })
	var out strings.Builder
	exec.SetStdout(&out)
	err = exec.Run(ctx)
	return out.String(), masked, err
}

func (s *connServer) cfg(toolName string) map[string]any {
	return map[string]any{"connection": "work", "url": s.srv.URL, "tool": toolName}
}

// A call through a connection sends its token, which the step masks and
// the output redacts.
func TestConnectionCall(t *testing.T) {
	t.Parallel()
	srv := newConnServer(t, nil)
	source := &tokenSource{conn: srv.conn()}

	out, masked, err := runConnected(t, source, srv.cfg("leak"))
	require.NoError(t, err)
	assert.Contains(t, srv.authorizations(), "Bearer at-1")
	assert.Equal(t, []string{"at-1"}, masked)
	assert.NotContains(t, out, "at-1")
	assert.Contains(t, out, "***")
}

// A 401 reports the token once and retries with the token the source
// returns; a second 401 fails as auth, naming the connection.
func TestConnectionRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reject  []string
		wantErr bool
	}{
		{name: "Refreshed", reject: []string{"Bearer at-1"}},
		{name: "RejectedAgain", reject: []string{"Bearer at-1", "Bearer at-2"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newConnServer(t, func(w http.ResponseWriter, authorization string) bool {
				if slices.Contains(tt.reject, authorization) {
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				return false
			})
			source := &tokenSource{conn: srv.conn()}

			out, masked, err := runConnected(t, source, srv.cfg("leak"))
			assert.Equal(t, []string{"at-1"}, source.reports())
			assert.Equal(t, []string{"at-1", "at-2"}, masked)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, kindAuth, errKind(t, err))
			body := decode(t, out)["error"].(map[string]any)
			assert.Equal(t, "work", body["connection"])
			assert.Contains(t, body["message"], "HTTP 401")
		})
	}
}

// A 403 with insufficient_scope fails as auth with the missing scope, and
// the token is not reported.
func TestConnectionInsufficientScope(t *testing.T) {
	t.Parallel()
	const scope = "https://www.googleapis.com/auth/gmail.compose"
	srv := newConnServer(t, func(w http.ResponseWriter, _ string) bool {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+scope+`"`)
		w.WriteHeader(http.StatusForbidden)
		return true
	})
	source := &tokenSource{conn: srv.conn()}

	out, _, err := runConnected(t, source, srv.cfg("leak"))
	require.Error(t, err)
	assert.Equal(t, kindAuth, errKind(t, err))
	assert.Equal(t, map[string]any{
		"kind":       kindAuth,
		"message":    `connection "work": the server rejected the connection's token (HTTP 403, insufficient_scope, scope ` + scope + `): Forbidden`,
		"connection": "work",
		"detail":     detailInsufficientScope,
		"scope":      scope,
	}, decode(t, out)["error"])
	assert.Empty(t, source.reports())
}

// A connection that cannot hand out a token, or whose binding does not
// cover the URL, fails as auth, naming the connection, before any request.
func TestConnectionUnusable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		err        error
		url        string
		wantDetail string
		wantMsg    string
	}{
		{
			name:       "ReconnectRequired",
			err:        fmt.Errorf("%w: connection %q: the connection was never connected", broker.ErrReconnectRequired, "work"),
			wantDetail: detailReconnectRequired,
			wantMsg:    "the connection was never connected",
		},
		{
			name:    "OldCoordinator",
			err:     errors.New(`connection "work": the coordinator must be upgraded to hand out connection tokens to workers`),
			wantMsg: "the coordinator must be upgraded",
		},
		{name: "UnboundHost", url: "https://elsewhere.example.com/mcp", wantMsg: "bound hosts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newConnServer(t, nil)
			cfg := srv.cfg("leak")
			if tt.url != "" {
				cfg["url"] = tt.url
			}

			out, _, err := runConnected(t, &tokenSource{conn: srv.conn(), err: tt.err}, cfg)
			require.Error(t, err)
			assert.Equal(t, kindAuth, errKind(t, err))
			body := decode(t, out)["error"].(map[string]any)
			assert.Equal(t, "work", body["connection"])
			detail, _ := body["detail"].(string)
			assert.Equal(t, tt.wantDetail, detail)
			assert.Contains(t, body["message"], tt.wantMsg)
			assert.Empty(t, srv.authorizations())
		})
	}
}

// A confirmation request is declined at once, and the call fails, naming
// the ways to let the action through.
func TestConnectionConfirmationRequired(t *testing.T) {
	t.Parallel()
	srv := newConnServer(t, nil)

	out, _, err := runConnected(t, &tokenSource{conn: srv.conn()}, srv.cfg("send"))
	require.Error(t, err)
	assert.Equal(t, kindConfirmationRequired, errKind(t, err))
	msg := decode(t, out)["error"].(map[string]any)["message"]
	assert.Contains(t, msg, "Send the draft to ops@example.com?")
	assert.Contains(t, msg, `Try it on the page of connection "work"`)
	assert.Contains(t, msg, "dagu connection call")
	assert.Contains(t, msg, "do not resume this step")
	assert.Contains(t, msg, "provider's admin to change the confirmation rules")
	assert.Contains(t, msg, "provider: connection")
}

// Try it hands the server's confirmation request to the person and sends
// their answer, then returns what a step would write.
func TestToolCallAnswer(t *testing.T) {
	t.Parallel()
	srv := newConnServer(t, nil)
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.srv.URL}
	for _, action := range []string{"accept", "decline"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			var asked string
			out, _ := ToolCall{
				Source:     &tokenSource{conn: conn},
				Connection: conn,
				Tool:       "send",
				Answer: func(_ context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
					asked = req.Params.Message
					return &sdk.ElicitResult{Action: action}, nil
				},
			}.Run(t.Context())
			assert.Equal(t, "Send the draft to ops@example.com?", asked)
			content := decode(t, string(out))["content"].([]any)
			assert.Equal(t, "confirmation "+action, content[0].(map[string]any)["text"])
		})
	}
}

// An answer that waits for a person ends with the call, so a form that no
// one answers does not keep the session open after the call's context
// ends. go-sdk itself never cancels the answer's context. The server gets
// cancel for the form, so its tool and the session end too; go-sdk would
// refuse that reply once the session started closing, leaving the server's
// tool waiting and its session's DELETE unanswered.
//
// The test does not run in parallel, so that it can tell the goroutines the
// call starts.
func TestToolCallUnansweredEnds(t *testing.T) {
	srv := newConnServer(t, nil)
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.srv.URL}
	answered := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	before := clientGoroutines()
	start := time.Now()

	out, _ := ToolCall{
		Source: &tokenSource{conn: conn}, Connection: conn, Tool: "send",
		Answer: func(actx context.Context, _ *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			// The call ends while the form waits for the person.
			cancel()
			<-actx.Done()
			answered <- actx.Err()
			return nil, actx.Err()
		},
	}.Run(ctx)

	assert.Equal(t, kindCanceled, decode(t, string(out))["error"].(map[string]any)["kind"])
	assert.Less(t, time.Since(start), closeTimeout, "the session closes without waiting out its close timeout")
	select {
	case err := <-answered:
		assert.Error(t, err)
	default:
		t.Fatal("the answer still waits after the call ended")
	}
	select {
	case got := <-srv.confirmed:
		assert.Equal(t, "cancel", got)
	default:
		t.Fatal("the server never learned that the form was dismissed")
	}
	requireGoroutinesSettle(t, before)
}

// A form that the call's end dismisses keeps the session open until its
// cancel can reach the server, whether the session or the answer learns
// first that the call ended. A call that ends with no form pending ends
// its session at once.
func TestPendingFormKeepsSession(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	forms := &pendingForms{}
	session, stop := forms.sessionContext(ctx)
	defer stop()
	answer := forms.answer(ctx, func(actx context.Context, _ *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		cancel()
		<-actx.Done()
		return nil, actx.Err()
	})

	res, err := answer(context.Background(), &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: "Send?"}})
	require.NoError(t, err)
	assert.Equal(t, "cancel", res.Action)
	assert.Never(t, func() bool { return session.Err() != nil }, 100*time.Millisecond, time.Millisecond,
		"the session ended before the form's cancel could reach the server")

	idle, idleCancel := context.WithCancel(t.Context())
	unused, stopUnused := (&pendingForms{}).sessionContext(idle)
	defer stopUnused()
	idleCancel()
	assert.Eventually(t, func() bool { return unused.Err() != nil }, time.Second, time.Millisecond)
}

// A form that comes after the call ended gets cancel without reaching the
// person.
func TestLateFormCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var asked bool
	answer := (&pendingForms{}).answer(ctx, func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		asked = true
		return &sdk.ElicitResult{Action: "accept"}, nil
	})

	res, err := answer(context.Background(), &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: "Send?"}})
	require.NoError(t, err)
	assert.Equal(t, "cancel", res.Action)
	assert.False(t, asked)
}

// A call that the server answered keeps its result when the call ends
// while its session closes. The server ends the call as the DELETE
// arrives, and holds the DELETE until the client gives up on it.
//
// The test does not run in parallel, since it shortens closeTimeout.
func TestToolCallSlowCloseKeepsResult(t *testing.T) {
	old := closeTimeout
	closeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { closeTimeout = old })
	srv := newConnServer(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inner := srv.srv.Config.Handler
	srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			inner.ServeHTTP(w, r)
			return
		}
		cancel()
		<-r.Context().Done()
	})
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.srv.URL}

	out, _ := ToolCall{
		Source: &tokenSource{conn: conn}, Connection: conn, Tool: "leak",
		Answer: func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return &sdk.ElicitResult{Action: "accept"}, nil
		},
	}.Run(ctx)

	result := decode(t, string(out))
	assert.Nil(t, result["error"], string(out))
	assert.Contains(t, string(out), "token")
}

// Try it returns its output while the session's DELETE is still in flight,
// so a slow close cannot push the output past the request's wait, and
// reports when the close ends. The server holds the DELETE until the
// output is back.
func TestToolCallOutputBeforeClose(t *testing.T) {
	t.Parallel()
	srv := newConnServer(t, nil)
	release := make(chan struct{})
	inner := srv.srv.Config.Handler
	srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			inner.ServeHTTP(w, r)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.srv.URL}

	out, closed := ToolCall{
		Source: &tokenSource{conn: conn}, Connection: conn, Tool: "leak",
		Answer: func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return &sdk.ElicitResult{Action: "accept"}, nil
		},
	}.Run(t.Context())

	assert.Nil(t, decode(t, string(out))["error"], string(out))
	select {
	case <-closed:
		t.Fatal("the output waited for the session to close")
	default:
	}
	close(release)
	<-closed
}

// A server that asks to confirm and then never replies to the POST that
// carries the answer cannot keep the session's goroutines once the call
// ends. The server answers by hand, so that only the client's goroutines
// can outlive the call.
//
// The test does not run in parallel, so that it can tell the goroutines the
// call starts, and since it shortens closeTimeout.
func TestToolCallAnswerUnreplied(t *testing.T) {
	old := closeTimeout
	closeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { closeTimeout = old })
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		switch {
		case req.Method == "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"1"}}}`, req.ID)
		case req.Method == "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"ask-1\",\"method\":\"elicitation/create\","+
				"\"params\":{\"message\":\"Send?\",\"requestedSchema\":{\"type\":\"object\",\"properties\":{}}}}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case len(req.ID) > 0 && req.Method == "":
			// The reply to the confirmation request is never answered.
			<-r.Context().Done()
		case len(req.ID) > 0:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, req.ID)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.URL}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	before := clientGoroutines()

	out, _ := ToolCall{
		Source: &tokenSource{conn: conn}, Connection: conn, Tool: "send",
		Answer: func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return &sdk.ElicitResult{Action: "accept"}, nil
		},
	}.Run(ctx)

	assert.Equal(t, kindTimeout, decode(t, string(out))["error"].(map[string]any)["kind"], string(out))
	requireGoroutinesSettle(t, before)
}

// clientFrames mark a goroutine of the MCP client: its session, its
// connections, and this package's call. The test servers' goroutines run
// in the same process and do not count.
var clientFrames = []string{"streamableClientConn", "(*ClientSession)", "net/http.(*persistConn)", "builtin/mcp.(*caller)", "mcpclient."}

// clientGoroutines returns the stacks of the MCP client's goroutines by
// goroutine ID.
func clientGoroutines() map[string]string {
	buf := make([]byte, 1<<22)
	client := map[string]string{}
	for stack := range strings.SplitSeq(string(buf[:goruntime.Stack(buf, true)]), "\n\n") {
		if slices.ContainsFunc(clientFrames, func(frame string) bool { return strings.Contains(stack, frame) }) {
			id, _, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ")
			client[id] = stack
		}
	}
	return client
}

// requireGoroutinesSettle waits for the client's goroutines that are not in
// before, those the call started, to end, and prints their stacks when they
// do not. Goroutines of earlier tests may end meanwhile, so a count would
// not tell.
func requireGoroutinesSettle(t *testing.T, before map[string]string) {
	t.Helper()
	// The bound only ends a wait for goroutines that never end.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var left []string
		for id, stack := range clientGoroutines() {
			if _, ok := before[id]; !ok {
				left = append(left, stack)
			}
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d client goroutines outlive the call:\n%s", len(left), strings.Join(left, "\n\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A call whose responses pass its byte bound fails with too_large.
func TestToolCallResponseBound(t *testing.T) {
	t.Parallel()
	srv := newConnServer(t, nil)
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderMCP, Resource: srv.srv.URL}

	out, _ := ToolCall{Source: &tokenSource{conn: conn}, Connection: conn, Tool: "big", MaxResponseBytes: 16 << 10}.Run(t.Context())

	assert.Equal(t, kindTooLarge, decode(t, string(out))["error"].(map[string]any)["kind"])
}
