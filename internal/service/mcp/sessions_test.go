// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
)

// A session client that disappears without sending DELETE leaves its session
// open, so the server ends it once the session has been idle, and the run
// watcher stops notifying it. A client that keeps its event stream open stays
// subscribed however long it sends nothing.
func TestIdleSessionEnds(t *testing.T) {
	t.Parallel()

	const (
		uri  = "dagu://runs/etl/r1"
		idle = 100 * time.Millisecond
	)
	svc := &Service{
		watchers:          make(map[string]*resourceWatcher),
		watchPollInterval: 10 * time.Millisecond,
		// No API answers here; polling errors must not end the watcher.
		watchMaxErrors: math.MaxInt,
	}
	svc.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "v0.0.0"}, &mcpsdk.ServerOptions{
		Capabilities:       &mcpsdk.ServerCapabilities{Resources: &mcpsdk.ResourceCapabilities{Subscribe: true}},
		SubscribeHandler:   svc.subscribe,
		UnsubscribeHandler: svc.unsubscribe,
	})
	// Each client reaches the same handler through a listener of its own, so
	// closing one listener cuts off one client only.
	handler := newHTTPHandler(svc.server, sseHeartbeatInterval, idle)
	listeningServer := httptest.NewServer(handler)
	t.Cleanup(listeningServer.Close)
	vanishingServer := httptest.NewServer(handler)

	ctx, cancel := context.WithTimeout(context.Background(), testConnectTimeout)
	defer cancel()
	listening := connectHTTPTestClient(t, ctx, listeningServer.URL, sessionRevision, nil, true)
	vanishing := connectHTTPTestClient(t, ctx, vanishingServer.URL, sessionRevision, nil, true)
	for _, session := range []*mcpsdk.ClientSession{listening, vanishing} {
		require.NoError(t, session.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: uri}))
	}
	subscribers := func() int {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		if watcher, ok := svc.watchers[uri]; ok {
			return len(watcher.sessions)
		}
		return 0
	}
	require.Equal(t, 2, subscribers())

	vanishingServer.CloseClientConnections()
	vanishingServer.Close()
	require.Eventually(t, func() bool { return subscribers() == 1 }, testConnectTimeout, 10*time.Millisecond)
	// Many idle periods later, the listening client is still subscribed.
	time.Sleep(5 * idle)
	require.Equal(t, 1, subscribers())
}

// A session's calls run as the caller that initialized it. A request of
// another caller, or of the same one after its access changed, finds no such
// session, so it runs nothing and its client initializes a session of its
// own.
func TestSessionServesItsCallerOnly(t *testing.T) {
	t.Parallel()

	user := func(id string, role auth.Role) context.Context {
		return auth.WithUser(t.Context(), &auth.User{ID: id, Role: role, WorkspaceAccess: auth.AllWorkspaceAccess()})
	}
	alice := user("alice", auth.RoleManager)
	tests := map[string]struct {
		first, second context.Context
		served        bool
	}{
		"SameCaller":  {first: alice, second: user("alice", auth.RoleManager), served: true},
		"NoAuth":      {first: t.Context(), second: t.Context(), served: true},
		"OtherUser":   {first: alice, second: user("bob", auth.RoleManager)},
		"ChangedRole": {first: alice, second: user("alice", auth.RoleViewer)},
		"ChangedNamespaces": {first: alice, second: auth.WithUser(t.Context(), &auth.User{
			ID: "alice", Role: auth.RoleManager, WorkspaceAccess: auth.AllWorkspaceAccess(),
			NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: "ops", Role: auth.RoleViewer}},
		})},
		"OtherAPIKey": {
			first:  auth.WithAPIKey(alice, &auth.APIKey{ID: "one"}),
			second: auth.WithAPIKey(alice, &auth.APIKey{ID: "two"}),
		},
		"OtherExternalSubject": {
			first:  extauthz.WithSubject(alice, extauthz.Subject{Type: extauthz.SubjectTypeUser, ID: "alice"}),
			second: extauthz.WithSubject(alice, extauthz.Subject{Type: extauthz.SubjectTypeUser, ID: "bob"}),
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls int
			server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "v0.0.0"}, nil)
			server.AddTool(&mcpsdk.Tool{Name: "count", InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
					calls++
					return &mcpsdk.CallToolResult{}, nil
				})
			handler := newHTTPHandler(server, sseHeartbeatInterval, time.Hour)
			send := func(ctx context.Context, method, id, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(ctx, method, "/mcp", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				if id != "" {
					req.Header.Set(sessionIDHeader, id)
				}
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				return res
			}
			const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"count","arguments":{}}}`

			res := send(tc.first, http.MethodPost, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
				`"protocolVersion":"`+sessionRevision+`","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			require.Equal(t, http.StatusOK, res.Code, res.Body)
			id := res.Header().Get(sessionIDHeader)
			require.NotEmpty(t, id)
			send(tc.first, http.MethodPost, id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)

			res = send(tc.second, http.MethodPost, id, call)
			if tc.served {
				require.Equal(t, http.StatusOK, res.Code, res.Body)
				assert.Equal(t, 1, calls)
				return
			}
			assert.Equal(t, http.StatusNotFound, res.Code)
			assert.Zero(t, calls)
			// Another caller cannot end the session either.
			assert.Equal(t, http.StatusNotFound, send(tc.second, http.MethodDelete, id, "").Code)
			assert.Equal(t, http.StatusOK, send(tc.first, http.MethodPost, id, call).Code)
			assert.Equal(t, 1, calls)
		})
	}
}
