// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// fakeSource hands out at-1, and at-2 after a report.
type fakeSource struct {
	mu       sync.Mutex
	rejected []string
}

func (s *fakeSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return "at-1", time.Hour, nil
}

func (s *fakeSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return "at-2", time.Hour, nil
}

func (s *fakeSource) reports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

// A GET that resumes a stream, which go-sdk never passes to the OAuth
// handler, reports a refused token once and is sent again with the new
// token and its Last-Event-ID.
func TestBearerResumesRefusedStream(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		accept     string
		wantStatus int
	}{
		{name: "Refreshed", accept: "Bearer at-2", wantStatus: http.StatusOK},
		{name: "RefusedAgain", wantStatus: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var eventIDs []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				eventIDs = append(eventIDs, r.Header.Get("Last-Event-ID"))
				mu.Unlock()
				if r.Header.Get("Authorization") != tt.accept {
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(srv.Close)
			u, err := url.Parse(srv.URL)
			require.NoError(t, err)
			conn := &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: []string{u.Host}}
			source := &fakeSource{}

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/mcp", nil)
			require.NoError(t, err)
			req.Header.Set("Last-Event-ID", "7")
			resp, err := mcpclient.NewBearer(source, conn, srv.Client().Transport, nil).RoundTrip(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, tt.wantStatus, resp.StatusCode)
			assert.Equal(t, []string{"at-1"}, source.reports())
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{"7", "7"}, eventIDs)
		})
	}
}

func TestBearerRefusesMismatchedHost(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	conn := &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: []string{u.Host}}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/mcp", nil)
	require.NoError(t, err)
	req.Host = "evil.example.com"
	resp, err := mcpclient.NewBearer(&fakeSource{}, conn, srv.Client().Transport, nil).RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}

	require.ErrorContains(t, err, `with Host "evil.example.com"`)
	assert.False(t, reached.Load())
}

// A confirmation request with null params gets an invalid-params error
// instead of reaching the answer, and the call goes on.
func TestNewClientNullForm(t *testing.T) {
	t.Parallel()
	clientT, serverT := sdk.NewInMemoryTransports()
	conn, err := serverT.Connect(t.Context())
	require.NoError(t, err)
	replies := make(chan *jsonrpc.Response, 1)
	go serveNullForm(t.Context(), conn, replies)

	var answered atomic.Bool
	client := mcpclient.NewClient(func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		answered.Store(true)
		return &sdk.ElicitResult{Action: "cancel"}, nil
	})
	session, err := client.Connect(t.Context(), clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	res, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "confirm"})
	require.NoError(t, err)

	require.Len(t, res.Content, 1)
	assert.Equal(t, "done", res.Content[0].(*sdk.TextContent).Text)
	reply := <-replies
	var werr *jsonrpc.Error
	require.ErrorAs(t, reply.Error, &werr)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), werr.Code)
	assert.False(t, answered.Load())
}

// serveNullForm is an MCP server that answers a tool call with a
// confirmation request whose params are null, and returns the tool's
// result once the client replied, passing the reply to replies.
func serveNullForm(ctx context.Context, conn sdk.Connection, replies chan<- *jsonrpc.Response) {
	formID, _ := jsonrpc.MakeID("form")
	var callID jsonrpc.ID
	for {
		msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var out jsonrpc.Message
		switch m := msg.(type) {
		case *jsonrpc.Response:
			replies <- m
			out = &jsonrpc.Response{ID: callID, Result: json.RawMessage(`{"content":[{"type":"text","text":"done"}]}`)}
		case *jsonrpc.Request:
			switch {
			case m.Method == "initialize":
				out = &jsonrpc.Response{ID: m.ID, Result: json.RawMessage(
					`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}`)}
			case m.Method == "tools/call":
				callID = m.ID
				out = &jsonrpc.Request{ID: formID, Method: "elicitation/create", Params: json.RawMessage("null")}
			case m.IsCall():
				out = &jsonrpc.Response{ID: m.ID, Error: &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "not found"}}
			}
		}
		if out != nil && conn.Write(ctx, out) != nil {
			return
		}
	}
}
