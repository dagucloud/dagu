// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v2/internal/testutil"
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
		api:               newRunAPI(t, "etl", "r1", ir.Waiting),
		watchers:          make(map[string]*resourceWatcher),
		watchPollInterval: 10 * time.Millisecond,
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

// A subscription needs the same access as a read of the run. A caller without
// it gets the answer for a run that does not exist, and no notice, also while
// another caller watches the same run.
func TestSubscribeNeedsRunAccess(t *testing.T) {
	t.Parallel()

	const (
		hidden  = "dagu://runs/etl/r1"
		missing = "dagu://runs/etl/r2"
	)
	svc := &Service{
		api:               newRunAPI(t, "etl", "r1", ir.Succeeded),
		watchers:          make(map[string]*resourceWatcher),
		watchPollInterval: 10 * time.Millisecond,
	}
	svc.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "v0.0.0"}, &mcpsdk.ServerOptions{
		Capabilities:       &mcpsdk.ServerCapabilities{Resources: &mcpsdk.ResourceCapabilities{Subscribe: true}},
		SubscribeHandler:   svc.subscribe,
		UnsubscribeHandler: svc.unsubscribe,
	})
	registerResources(svc.server, svc)
	handler := newHTTPHandler(svc.server, sseHeartbeatInterval, sessionIdleTimeout)

	// insider sees every namespace, and stranger only one other than that of
	// the run.
	insider := &auth.User{ID: "insider", Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud}
	stranger := &auth.User{
		ID: "stranger", Role: auth.RoleNone, AuthProvider: auth.AuthProviderCloud,
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: "sales", Role: auth.RoleViewer}},
	}
	// connect returns a client of user, and the notices that it gets.
	connect := func(t *testing.T, ctx context.Context, version string, user *auth.User) (*mcpsdk.ClientSession, <-chan string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
		}))
		t.Cleanup(server.Close)
		notices := make(chan string, 10)
		return connectHTTPTestClient(t, ctx, server.URL, version, &mcpsdk.ClientOptions{
			ResourceUpdatedHandler: func(_ context.Context, req *mcpsdk.ResourceUpdatedNotificationRequest) { notices <- req.Params.URI },
		}, true), notices
	}
	for _, version := range []string{sessionRevision, sessionlessRevision} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), testConnectTimeout)
			defer cancel()
			member, memberNotices := connect(t, ctx, version, insider)
			outsider, outsiderNotices := connect(t, ctx, version, stranger)

			_, err := outsider.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: hidden})
			require.Error(t, err)
			if version == sessionlessRevision {
				// The client does not report a refusal, so only the notices tell.
				_ = outsider.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: hidden})
			} else {
				for _, suffix := range []string{"", "/logs"} {
					hiddenErr := outsider.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: hidden + suffix})
					require.Error(t, hiddenErr)
					missingErr := outsider.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: missing + suffix})
					require.Error(t, missingErr)
					require.Equal(t, strings.ReplaceAll(missingErr.Error(), missing, hidden), hiddenErr.Error())
				}
			}

			// The server can send a notice before the stream of the client
			// takes it, so subscribe until one arrives. The run has ended, so
			// each new subscription brings one.
			require.Eventually(t, func() bool {
				if err := member.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: hidden}); err != nil {
					return false
				}
				select {
				case uri := <-memberNotices:
					return uri == hidden
				case <-time.After(250 * time.Millisecond):
					_ = member.Unsubscribe(ctx, &mcpsdk.UnsubscribeParams{URI: hidden})
					return false
				}
			}, testConnectTimeout, 10*time.Millisecond)
			require.Empty(t, outsiderNotices)
		})
	}
}

// newRunAPI returns an API of the default namespace whose only run is a run
// of the DAG name with status.
func newRunAPI(t *testing.T, name, dagRunID string, status ir.Status) *frontendapi.API {
	t.Helper()

	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	attempt, err := repo.CreateAttempt(t.Context(), &ir.DAG{Name: name, YamlData: []byte("name: " + name)}, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(t.Context()))
	ref := ir.NewDAGRunRef(name, dagRunID)
	require.NoError(t, attempt.Write(t.Context(), ir.DAGRunStatus{
		Name: name, DAGRunID: dagRunID, Root: ref, AttemptID: attempt.ID(), Status: status,
	}))
	require.NoError(t, attempt.Close(t.Context()))
	cfg := &config.Config{}
	return frontendapi.New(nil, repo, nil, nil, runtime.NewManager(repo, nil, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil, withDefaultNamespace(t))
}

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + sessionRevision +
	`","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// sessionRequest returns a request of a session client for session id, or for
// a new session when id is empty.
func sessionRequest(ctx context.Context, method, id, body string) *http.Request {
	req := httptest.NewRequestWithContext(ctx, method, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if id != "" {
		req.Header.Set(sessionIDHeader, id)
	}
	return req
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
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, sessionRequest(ctx, method, id, body))
				return res
			}
			const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"count","arguments":{}}}`

			res := send(tc.first, http.MethodPost, "", initializeBody)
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

// writeHook calls before ahead of the first write of a response.
type writeHook struct {
	*httptest.ResponseRecorder
	before func()
}

func (w *writeHook) Write(data []byte) (int, error) {
	if before := w.before; before != nil {
		w.before = nil
		before()
	}
	return w.ResponseRecorder.Write(data)
}

// The session is its caller's before the response tells its ID, so no other
// caller can take it first.
func TestSessionHasItsCallerFromTheStart(t *testing.T) {
	t.Parallel()

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "v0.0.0"}, nil)
	handler := newHTTPHandler(server, sseHeartbeatInterval, time.Hour)
	user := func(id string) context.Context {
		return auth.WithUser(t.Context(), &auth.User{ID: id, Role: auth.RoleManager})
	}
	const ping = `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	other, own := httptest.NewRecorder(), httptest.NewRecorder()
	res := &writeHook{ResponseRecorder: httptest.NewRecorder()}
	res.before = func() {
		// A session that served the request would answer it only after the
		// response that this write holds up.
		ctx, cancel := context.WithTimeout(user("bob"), time.Second)
		defer cancel()
		handler.ServeHTTP(other, sessionRequest(ctx, http.MethodPost, res.Header().Get(sessionIDHeader), ping))
	}
	handler.ServeHTTP(res, sessionRequest(user("alice"), http.MethodPost, "", initializeBody))
	require.Equal(t, http.StatusOK, res.Code, res.Body)
	assert.Equal(t, http.StatusNotFound, other.Code)

	handler.ServeHTTP(own, sessionRequest(user("alice"), http.MethodPost, res.Header().Get(sessionIDHeader), ping))
	assert.Equal(t, http.StatusOK, own.Code, own.Body)
}
