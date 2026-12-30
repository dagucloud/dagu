// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

const (
	gatewaySecret = "gw-secret-token-1"
	gatewayNext   = "gw-secret-token-2"
)

// A call returns the server's text and structuredContent with the
// credential removed, and an MCP error answer as a tool error.
func TestGatewayCallAnswers(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, nil)
	access := srv.access(gatewaySecret)

	res, err := GatewayCall{Access: access, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "echo ***", res.Text)
	assert.JSONEq(t, `{"auth":"Bearer ***"}`, string(res.Structured))
	assert.False(t, res.IsError)

	res, err = GatewayCall{Access: access, Connection: "docs", Tool: "missing", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, res.Text, "missing")
}

// A call whose dial the access refuses for the server's address gets
// connection_forbidden.
func TestGatewayCallAddressRefused(t *testing.T) {
	t.Parallel()
	access := &fakeAccess{endpoint: "https://mcp.example.com/mcp", token: gatewaySecret,
		base: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, mcpprobe.ErrAddressRefused })}

	_, err := GatewayCall{Access: access, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	assert.Equal(t, runctx.MCPConnectionForbidden, mcpCallError(t, err).Outcome)
}

// A server that asks to confirm the action gets a decline at once, and the
// call gets confirmation_required.
func TestGatewayCallDeclinesConfirmation(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, nil)

	_, err := GatewayCall{Access: srv.access(gatewaySecret), Connection: "docs", Tool: "confirm", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	assert.Equal(t, runctx.MCPConfirmationRequired, mcpCallError(t, err).Outcome)
	assert.Contains(t, err.Error(), `Try it on the page of connection "docs"`)
	assert.Equal(t, []string{"decline"}, srv.answers())
}

// An OAuth call that the server answers 401 reports the token and tries
// again once with the token the report returns. A static call never tries
// again: its 401 gives reconnect_required.
func TestGatewayCallRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		refresh bool
		// accepted is the token the server takes.
		accepted    string
		wantOutcome runctx.MCPOutcome
		wantReports int
	}{
		{name: "Refreshed", refresh: true, accepted: gatewayNext, wantReports: 1},
		{name: "RejectedAgain", refresh: true, accepted: "none", wantOutcome: runctx.MCPAuthRejected, wantReports: 2},
		{name: "Static", accepted: gatewayNext, wantOutcome: runctx.MCPReconnectRequired, wantReports: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newGatewayServer(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Header.Get("Authorization") != "Bearer "+tt.accepted {
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				return false
			})
			access := srv.access(gatewaySecret)
			res, err := GatewayCall{Access: access, Refresh: tt.refresh, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
			if tt.wantOutcome == "" {
				require.NoError(t, err)
				assert.Equal(t, "echo ***", res.Text)
			} else {
				assert.Equal(t, tt.wantOutcome, mcpCallError(t, err).Outcome)
			}
			assert.Equal(t, tt.wantReports, access.reported())
		})
	}
}

// A 401 to the DELETE that closes the session never changes the call: its
// result stands, the token is not reported, and the call is not sent again.
func TestGatewayCallCloseRejected(t *testing.T) {
	t.Parallel()
	closed := make(chan struct{}, 1)
	srv := newGatewayServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		w.WriteHeader(http.StatusUnauthorized)
		closed <- struct{}{}
		return true
	})
	access := srv.access(gatewaySecret)

	res, err := GatewayCall{Access: access, Refresh: true, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "echo ***", res.Text)
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the session was not closed")
	}
	assert.Zero(t, access.reported())
	assert.Equal(t, int32(1), srv.leaks.Load())
}

// The call waits for the report of a 401 only until its own time ends,
// and gets upstream_unavailable. The report goes on, as a refresh in
// flight does, and finishes after the call.
func TestGatewayCallReportBounded(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	})
	access := srv.access(gatewaySecret)
	access.hang = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The call's time ends once the report has started, however long the
	// 401 takes to arrive.
	access.onReport = cancel

	_, err := GatewayCall{Access: access, Refresh: true, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(ctx)
	cerr := mcpCallError(t, err)
	assert.Equal(t, runctx.MCPUpstreamUnavailable, cerr.Outcome)
	assert.Equal(t, "the call did not finish in time", cerr.Text)
	assert.Zero(t, access.reported())
	close(access.hang)
	assert.Eventually(t, func() bool { return access.reported() == 1 }, 10*time.Second, 10*time.Millisecond)
}

// A 401 to the tools/call request, which the server did not take, gets one
// retry with the token that the report returns, in a new session.
func TestGatewayCallToolRejected(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer "+gatewaySecret && toolsCallRequest(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		return false
	})
	access := srv.access(gatewaySecret)

	res, err := GatewayCall{Access: access, Refresh: true, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "echo ***", res.Text)
	assert.Equal(t, 1, access.reported())
	assert.Equal(t, int32(1), srv.leaks.Load())
}

// Only a 401 while the session opens, or to the tools/call request itself,
// lets the call be tried again: a 401 to a later request, such as a GET
// that resumes the answer of a tools/call that the server took, does not.
func TestRejectWatch(t *testing.T) {
	t.Parallel()
	rejecting := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody, Request: req}, nil
	})
	tests := []struct {
		name          string
		calling       bool
		method        string
		body          string
		wantPhase     int
		wantRetryable bool
	}{
		{name: "Opening", method: http.MethodPost, body: `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, wantPhase: phaseOpening, wantRetryable: true},
		{name: "ToolsCall", calling: true, method: http.MethodPost, body: `{"jsonrpc":"2.0","id":2,"method":"tools/call"}`, wantPhase: phaseCall, wantRetryable: true},
		{name: "Resume", calling: true, method: http.MethodGet, wantPhase: phaseCall},
		{name: "Notification", calling: true, method: http.MethodPost, body: `{"jsonrpc":"2.0","method":"notifications/cancelled"}`, wantPhase: phaseCall},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := &rejectWatch{base: rejecting}
			w.calling.Store(tt.calling)
			req, err := http.NewRequest(tt.method, "https://docs.example.com/mcp", strings.NewReader(tt.body))
			require.NoError(t, err)
			resp, err := w.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			rejected, phase, retryable := w.rejection()
			assert.True(t, rejected)
			assert.Equal(t, tt.wantPhase, phase)
			assert.Equal(t, tt.wantRetryable, retryable)
		})
	}
}

// The call is sent only while the connection is still current once the
// session opened: a rotation during the opening stops it.
func TestGatewayCallChangedBeforeCall(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, nil)
	changed := &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged, Text: `connection "docs" was rotated`}

	_, err := GatewayCall{
		Access: srv.access(gatewaySecret), Current: func(context.Context) error { return changed },
		Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`),
	}.Run(context.Background())
	assert.Equal(t, changed, mcpCallError(t, err))
	assert.Zero(t, srv.leaks.Load())
}

// A tool that asks for input gets confirmation_required, and the gateway
// sends its tools/call once, never again with an answer.
func TestGatewayCallInputRequired(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := newGatewayServer(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if toolsCallRequest(r) {
			posts.Add(1)
		}
		return false
	})

	_, err := GatewayCall{Access: srv.access(gatewaySecret), Connection: "docs", Tool: "ask", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
	assert.Equal(t, runctx.MCPConfirmationRequired, mcpCallError(t, err).Outcome)
	assert.Equal(t, int32(1), posts.Load())
}

// An HTTP status of the server gives its own outcome, with the Retry-After
// of a 429 and the scope of a 403 with insufficient_scope. An invalid
// Retry-After is dropped and holds nothing.
func TestGatewayCallStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		status      int
		header      map[string]string
		wantOutcome runctx.MCPOutcome
		wantText    string
		wantRetry   string
		// wantWait is the time that the Retry-After names.
		wantWait time.Duration
	}{
		{name: "RateLimited", status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "30"},
			wantOutcome: runctx.MCPRateLimited, wantText: staticRateLimited, wantRetry: "30", wantWait: 30 * time.Second},
		{name: "RetryAfterInvalid", status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "soon"},
			wantOutcome: runctx.MCPRateLimited, wantText: staticRateLimited},
		{name: "RetryAfterSigned", status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "+60"},
			wantOutcome: runctx.MCPRateLimited, wantText: staticRateLimited},
		{name: "RetryAfterHuge", status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "99999999999999999999"},
			wantOutcome: runctx.MCPRateLimited, wantText: staticRateLimited, wantRetry: "99999999999999999999", wantWait: math.MaxInt32 * time.Second},
		{name: "Scope", status: http.StatusForbidden, header: map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="docs.write"`},
			wantOutcome: runctx.MCPInsufficientScope, wantText: `the server needs the scope "docs.write"`},
		{name: "Unavailable", status: http.StatusBadGateway, wantOutcome: runctx.MCPUpstreamUnavailable, wantText: "the server answered HTTP 502"},
		{name: "NotFound", status: http.StatusNotFound, wantOutcome: runctx.MCPUpstreamError, wantText: "the server answered HTTP 404"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newGatewayServer(t, func(w http.ResponseWriter, _ *http.Request) bool {
				for name, value := range tt.header {
					w.Header().Set(name, value)
				}
				w.WriteHeader(tt.status)
				return true
			})
			start := time.Now()
			_, err := GatewayCall{Access: srv.access(gatewaySecret), Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(context.Background())
			cerr := mcpCallError(t, err)
			assert.Equal(t, tt.wantOutcome, cerr.Outcome)
			assert.Equal(t, tt.wantText, cerr.Text)
			assert.Equal(t, tt.wantRetry, cerr.RetryAfter)
			if tt.wantWait == 0 {
				assert.True(t, cerr.RetryAt.IsZero())
			} else {
				assert.WithinRange(t, cerr.RetryAt, start.Add(tt.wantWait), time.Now().Add(tt.wantWait))
			}
		})
	}
}

// A call that fails before its transport gets tools/call, such as on a
// failed opening of its session, a rotation once the session opened, or
// arguments that the SDK cannot send, is not dispatched. One that failed
// after the transport got it is.
func TestGatewayCallDispatched(t *testing.T) {
	t.Parallel()
	unavailable := func(match func(*http.Request) bool) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if !match(r) {
				return false
			}
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
	}
	changed := func(context.Context) error {
		return &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged, Text: `connection "docs" was rotated`}
	}
	tests := []struct {
		name           string
		intercept      func(http.ResponseWriter, *http.Request) bool
		current        func(context.Context) error
		args           string
		wantOutcome    runctx.MCPOutcome
		wantDispatched bool
	}{
		{name: "OpeningFails", intercept: unavailable(func(r *http.Request) bool { return !toolsCallRequest(r) }),
			wantOutcome: runctx.MCPUpstreamUnavailable},
		{name: "ChangedOnceOpened", current: changed, wantOutcome: runctx.MCPConnectionChanged},
		{name: "RejectedBeforeRequest", args: `{"q":`, wantOutcome: runctx.MCPUpstreamError},
		{name: "ToolsCallFails", intercept: unavailable(toolsCallRequest),
			wantOutcome: runctx.MCPUpstreamUnavailable, wantDispatched: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newGatewayServer(t, tt.intercept)
			args := cmp.Or(tt.args, `{}`)
			_, err := GatewayCall{Access: srv.access(gatewaySecret), Current: tt.current,
				Connection: "docs", Tool: "leak", Arguments: json.RawMessage(args)}.Run(context.Background())
			cerr := mcpCallError(t, err)
			assert.Equal(t, tt.wantOutcome, cerr.Outcome)
			assert.Equal(t, tt.wantDispatched, cerr.Dispatched)
		})
	}
}

// toolsCallRequest reports whether r, a request that the server got, is
// the POST of a tools/call, and leaves its body for the server to read.
func toolsCallRequest(r *http.Request) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return r.Method == http.MethodPost && bytes.Contains(body, []byte(`"method":"tools/call"`))
}

// mcpCallError returns err as the *runctx.MCPCallError it must be.
func mcpCallError(t *testing.T, err error) *runctx.MCPCallError {
	t.Helper()
	var cerr *runctx.MCPCallError
	require.True(t, errors.As(err, &cerr), "error %v", err)
	return cerr
}

// gatewayServer is an MCP server over TLS. Its tool leak echoes the first
// secret, its tool confirm asks to confirm the action, and its tool ask
// returns a result that asks for input.
type gatewayServer struct {
	srv *httptest.Server
	// leaks counts the calls of leak.
	leaks atomic.Int32

	mu       sync.Mutex
	answered []string
}

// newGatewayServer starts a server. intercept, when set, may answer a
// request in place of the server, and reports whether it did.
func newGatewayServer(t *testing.T, intercept func(http.ResponseWriter, *http.Request) bool) *gatewayServer {
	t.Helper()
	g := &gatewayServer{}
	server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	server.AddTool(tool("leak", func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		g.leaks.Add(1)
		return &sdk.CallToolResult{Content: text("echo " + gatewaySecret), StructuredContent: map[string]any{"auth": "Bearer " + gatewaySecret}}, nil
	}))
	server.AddTool(tool("ask", func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{InputRequests: sdk.InputRequestMap{
			"confirm": &sdk.ElicitParams{Message: "Send it?", RequestedSchema: map[string]any{"type": "object"}},
		}}, nil
	}))
	server.AddTool(tool("confirm", func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		res, err := req.Session.Elicit(ctx, &sdk.ElicitParams{Message: "Send it?", RequestedSchema: map[string]any{"type": "object"}})
		if err != nil {
			return nil, err
		}
		g.mu.Lock()
		g.answered = append(g.answered, res.Action)
		g.mu.Unlock()
		return &sdk.CallToolResult{Content: text("not sent")}, nil
	}))
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if intercept != nil && intercept(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gatewayServer) answers() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.answered...)
}

// access returns an access that sends token, masks gatewaySecret, and
// whose transports send gatewayNext once a 401 is reported. With onReport
// set, a report calls it as it starts. With hang set, a report waits until
// hang is closed.
func (g *gatewayServer) access(token string) *fakeAccess {
	return &fakeAccess{endpoint: g.srv.URL, base: g.srv.Client().Transport, token: token}
}

type fakeAccess struct {
	endpoint string
	base     http.RoundTripper
	onReport func()
	hang     chan struct{}

	mu      sync.Mutex
	token   string
	reports int
}

func (a *fakeAccess) Endpoint() string { return a.endpoint }

func (a *fakeAccess) Transport() http.RoundTripper {
	a.mu.Lock()
	token := a.token
	a.mu.Unlock()
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+token)
		return a.base.RoundTrip(req)
	})
}

func (a *fakeAccess) Mask(text string) string { return strings.ReplaceAll(text, gatewaySecret, "***") }

func (a *fakeAccess) Schema(schema json.RawMessage) (json.RawMessage, error) { return schema, nil }

func (a *fakeAccess) Result(raw json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(a.Mask(string(raw))), nil
}

func (a *fakeAccess) Structured(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return a.Result(raw)
}

func (a *fakeAccess) Rejected(context.Context) error {
	if a.onReport != nil {
		a.onReport()
	}
	if a.hang != nil {
		<-a.hang
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reports++
	a.token = gatewayNext
	return nil
}

func (a *fakeAccess) reported() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reports
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
