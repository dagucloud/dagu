// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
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

// The report of a 401 ends with the call's time: a report that waits, as
// for a lock that another process holds, gives upstream_unavailable.
func TestGatewayCallReportBounded(t *testing.T) {
	t.Parallel()
	srv := newGatewayServer(t, func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	})
	access := srv.access(gatewaySecret)
	access.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err := GatewayCall{Access: access, Connection: "docs", Tool: "leak", Arguments: json.RawMessage(`{}`)}.Run(ctx)
	cerr := mcpCallError(t, err)
	assert.Equal(t, runctx.MCPUpstreamUnavailable, cerr.Outcome)
	assert.Equal(t, "the call did not finish in time", cerr.Text)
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

// mcpCallError returns err as the *runctx.MCPCallError it must be.
func mcpCallError(t *testing.T, err error) *runctx.MCPCallError {
	t.Helper()
	var cerr *runctx.MCPCallError
	require.True(t, errors.As(err, &cerr), "error %v", err)
	return cerr
}

// gatewayServer is an MCP server over TLS. Its tool leak echoes the first
// secret, and its tool confirm asks to confirm the action.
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
// sends gatewayNext once a 401 is reported. With hang set, a report waits
// for the end of its context.
func (g *gatewayServer) access(token string) *fakeAccess {
	return &fakeAccess{endpoint: g.srv.URL, base: g.srv.Client().Transport, token: token}
}

type fakeAccess struct {
	endpoint string
	base     http.RoundTripper

	hang bool

	mu      sync.Mutex
	token   string
	reports int
}

func (a *fakeAccess) Endpoint() string { return a.endpoint }

func (a *fakeAccess) Transport() http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		a.mu.Lock()
		token := a.token
		a.mu.Unlock()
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

func (a *fakeAccess) Rejected(ctx context.Context) error {
	if a.hang {
		<-ctx.Done()
		return ctx.Err()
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
