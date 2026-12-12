// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Production routes must refresh the local caller even without projects. The
// remote credential's access must not keep DAG environment visible after a
// local role downgrade, or keep an idle stream alive after revocation.
func TestSetupSSERouteRefreshesRemoteCallerWithoutProjects(t *testing.T) {
	t.Parallel()
	frames := make(chan string, 1)
	frame := "event: message\ndata: {\"topic\":\"dag:demo\",\"payload\":{\"dag\":{\"env\":[\"DUMMY=example\"]}}}\n\n"
	frames <- frame
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		for {
			select {
			case frame := <-frames:
				_, _ = io.WriteString(w, frame)
				_ = http.NewResponseController(w).Flush()
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(remote.Close)
	var role atomic.Value
	role.Store(authmodel.RoleDeveloper)
	var revoked atomic.Bool
	var checks atomic.Int64
	cfg := &config.Config{}
	cfg.Server.Auth.Mode = config.AuthModeBuiltin
	cfg.Server.SSE.HeartbeatInterval = 10 * time.Millisecond
	srv := &Server{
		config:             cfg,
		apiV1:              apiv1.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, nil, nil),
		authService:        authservice.New(nil, authservice.Config{}),
		remoteNodeResolver: remotenode.NewResolver([]config.RemoteNode{{Name: "edge", APIBaseURL: remote.URL}}, nil),
		socketUser: func(context.Context, string) (*authmodel.User, string, error) {
			user := &authmodel.User{ID: "u1", Role: role.Load().(authmodel.Role), AuthProvider: authmodel.AuthProviderCloud, WorkspaceAccess: authmodel.AllWorkspaceAccess()}
			gone := revoked.Load()
			checks.Add(1)
			if gone {
				return nil, "", authservice.ErrNotBound
			}
			return user, "generation", nil
		},
	}
	router := chi.NewMux()
	srv.setupSSERoute(testContext(t), router, "/api/v1")
	t.Cleanup(srv.sseMultiplexer.Shutdown)
	if srv.appStream != nil {
		t.Cleanup(srv.appStream.Shutdown)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "test", Net: "unix"})
		router.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(proxy.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/api/v1/events/stream?remoteNode=edge&topic=dag:demo", nil)
	require.NoError(t, err)
	resp, err := proxy.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	reader := bufio.NewReader(resp.Body)
	readFrame := func() string {
		t.Helper()
		var frame strings.Builder
		for {
			line, err := reader.ReadString('\n')
			require.NoError(t, err)
			frame.WriteString(line)
			if line == "\n" {
				return frame.String()
			}
		}
	}
	send := func(frame string) {
		t.Helper()
		select {
		case frames <- frame:
		case <-ctx.Done():
			t.Fatal("remote stream stopped accepting frames")
		}
	}
	assert.Contains(t, readFrame(), "DUMMY=example")
	role.Store(authmodel.RoleViewer)
	before := checks.Load()
	require.Eventually(t, func() bool { return checks.Load() > before }, time.Second, time.Millisecond)
	send(frame)
	got := readFrame()
	assert.Contains(t, got, `"topic":"dag:demo"`)
	assert.NotContains(t, got, "example")
	revoked.Store(true)
	tail, err := io.ReadAll(reader)
	require.NoError(t, err, "heartbeat recheck must close an idle revoked stream")
	assert.Empty(t, tail)
}

func TestSetupSSERouteAnonymousAndBasicCallerWithoutProjects(t *testing.T) {
	t.Parallel()
	for _, mode := range []config.AuthMode{config.AuthModeNone, config.AuthModeBasic} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Server.Auth.Mode = mode
			cfg.Server.Auth.Basic.Username = "test-user"
			cfg.Server.Auth.Basic.Password = "test-password"
			cfg.Server.SSE.HeartbeatInterval = 10 * time.Millisecond
			srv := &Server{config: cfg, apiV1: &apiv1.API{}}
			router := chi.NewMux()
			srv.setupSSERoute(testContext(t), router, "/api/v1")
			t.Cleanup(srv.sseMultiplexer.Shutdown)
			if srv.appStream != nil {
				t.Cleanup(srv.appStream.Shutdown)
			}
			users := make(chan *authmodel.User, 1)
			srv.sseMultiplexer.RegisterFetcher(sse.TopicTypeQueues, func(ctx context.Context, _ string) (any, error) {
				ctx, err := asStreamCaller(ctx)
				if err != nil {
					return nil, err
				}
				user, _ := authmodel.UserFromContext(ctx)
				select {
				case users <- user:
				default:
				}
				return map[string]any{}, nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?topic=queues:", nil).WithContext(ctx)
			if mode == config.AuthModeBasic {
				denied := httptest.NewRecorder()
				router.ServeHTTP(denied, req)
				require.Equal(t, http.StatusUnauthorized, denied.Code)
				req.SetBasicAuth("test-user", "test-password")
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				router.ServeHTTP(httptest.NewRecorder(), req)
			}()
			select {
			case user := <-users:
				require.NotNil(t, user)
				assert.Equal(t, authmodel.RoleAdmin, user.Role)
			case <-time.After(time.Second):
				t.Fatal("admitted stream failed to refresh its caller")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("stream did not stop")
			}
		})
	}
}

// A remote event applies the current caller's role even after the stream
// opened with a higher role. Lost authentication must not forward its payload.
func TestRemoteStreamRedactionRefreshesCaller(t *testing.T) {
	t.Parallel()
	var role atomic.Value
	role.Store(authmodel.RoleDeveloper)
	var revoked atomic.Bool
	caller, opened := openStreamCaller(t, func() *authmodel.User {
		if revoked.Load() {
			return nil
		}
		return &authmodel.User{ID: "u1", Role: role.Load().(authmodel.Role), AuthProvider: authmodel.AuthProviderCloud}
	})
	srv := &Server{apiV1: &apiv1.API{}}
	body := []byte(`{"dag":{"env":["DUMMY=example"]}}`)
	got, err := srv.redactRemoteStreamDAG(opened, body)
	require.NoError(t, err)
	assert.JSONEq(t, string(body), string(got))
	role.Store(authmodel.RoleViewer)
	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	got, err = srv.redactRemoteStreamDAG(opened, body)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "example")
	revoked.Store(true)
	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	got, err = srv.redactRemoteStreamDAG(opened, body)
	require.Error(t, err)
	assert.Empty(t, got)
}

// A stream authenticates its caller again with the credentials it opened
// with, so a revoked credential stops its project topics once the last
// answer is older than streamCallerRecheck.
func TestStreamCallerAuthenticatesAgain(t *testing.T) {
	t.Parallel()
	var revoked atomic.Bool
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if revoked.Load() || r.Header.Get("Authorization") != "Bearer key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(authmodel.WithUser(r.Context(), &authmodel.User{ID: "u1"})))
		})
	}

	var caller *streamCaller
	handler := streamCallerMiddleware(authenticate)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, _ = r.Context().Value(streamCallerKey{}).(*streamCaller)
	}))
	req := httptest.NewRequest(http.MethodGet, "/events/stream", nil)
	req.Header.Set("Authorization", "Bearer key")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, caller)

	user, err := caller.current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "u1", user.ID)

	revoked.Store(true)
	_, err = caller.current(t.Context())
	require.NoError(t, err, "the last answer stands until it is streamCallerRecheck old")

	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	_, err = caller.current(t.Context())
	assert.ErrorIs(t, err, errStreamCallerGone)
}

// A stream reads only as the user that opened it: credentials that come to
// authenticate another user, as a desktop socket bound to another account
// does, no longer authenticate the stream.
func TestStreamCallerKeepsItsUser(t *testing.T) {
	t.Parallel()
	var id atomic.Value
	id.Store("u1")
	caller, opened := openStreamCaller(t, func() *authmodel.User { return &authmodel.User{ID: id.Load().(string)} })

	user, err := caller.fresh(opened)
	require.NoError(t, err)
	assert.Equal(t, "u1", user.ID)

	id.Store("u2")
	_, err = caller.fresh(opened)
	assert.ErrorIs(t, err, errStreamCallerGone)
}

// openStreamCaller opens a stream whose credentials authenticate the user
// that user returns at each check, and returns its caller with the context
// of the opening request.
func openStreamCaller(t *testing.T, user func() *authmodel.User) (*streamCaller, context.Context) {
	t.Helper()
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(authmodel.WithUser(r.Context(), user())))
		})
	}
	var (
		caller *streamCaller
		opened context.Context
	)
	handler := streamCallerMiddleware(authenticate)(authenticate(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, _ = r.Context().Value(streamCallerKey{}).(*streamCaller)
		opened = r.Context()
	})))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/events/stream", nil))
	require.NotNil(t, caller)
	return caller, opened
}

// A stream admits its caller again with every middleware that admitted it,
// so a caller that loses an authorization the stream needs, such as access
// to remote nodes, no longer reads.
func TestStreamCallerAuthorizesAgain(t *testing.T) {
	t.Parallel()
	var denied atomic.Bool
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(authmodel.WithUser(r.Context(), &authmodel.User{ID: "u1"})))
		})
	}
	authorize := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if denied.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	var caller *streamCaller
	handler := streamCallerMiddleware(authenticate, authorize)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, _ = r.Context().Value(streamCallerKey{}).(*streamCaller)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/events/stream", nil))
	require.NotNil(t, caller)

	_, err := caller.fresh(t.Context())
	require.NoError(t, err)
	denied.Store(true)
	_, err = caller.fresh(t.Context())
	assert.ErrorIs(t, err, errStreamCallerGone)
}

// The store cache records a closed project released once it has told the
// streams, so the project's watch stops at once. Ending the project's
// topics waits for their fetches, so a stalled fetch must not hold up the
// cache.
func TestClosedProjectEndsTopicsApart(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	ended := make(chan error, 1)
	var halted atomic.Bool
	streams := newProjectStreams(nil, &persisfile.ProjectStoreCache{}, nil)
	streams.watches["id-infra"] = &projectWatch{
		project: project.Project{ID: "id-infra", Name: "infra"},
		end: func(err error) {
			<-release
			ended <- err
		},
		stop: func() { halted.Store(true) },
	}

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		streams.changed(nil)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the change waited for the topics to end")
	}
	assert.True(t, halted.Load(), "the watch stops before the change returns")
	close(release)
	assert.EqualError(t, <-ended, `project "infra" not found`)
}

// A project's file changes keep waking its topics after a burst that the
// stream dropped the subscription for, and the burst wakes every topic.
func TestAppEventsFollowPastDroppedBurst(t *testing.T) {
	t.Parallel()
	hub := sse.NewAppHub()
	events, unsubscribe := hub.Subscribe(t.Context())
	// More changes than the subscription buffers, published before any is
	// read, drop the subscription.
	for i := range 64 {
		hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: fmt.Sprintf("d%d.yaml", i)})
	}

	woken := make(chan sse.AppEvent, 128)
	go followAppEvents(t.Context(), hub.Subscribe, events, unsubscribe, func(event sse.AppEvent) { woken <- event })
	await := func(match func(sse.AppEvent) bool) {
		t.Helper()
		for {
			select {
			case event := <-woken:
				if match(event) {
					return
				}
			case <-time.After(5 * time.Second):
				require.FailNow(t, "no wake arrived")
			}
		}
	}
	await(func(event sse.AppEvent) bool { return event.Type == sse.AppEventTypeReset })
	hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: "after.yaml"})
	await(func(event sse.AppEvent) bool { return event.FileName == "after.yaml" })
}

// The default project's topics keep their wakes after a burst of file
// changes that the stream dropped the bridge's subscription for, as a sync
// that changes many DAG files at once can make it.
func TestAppEventBridgeSurvivesDroppedBurst(t *testing.T) {
	t.Parallel()
	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)
	// No file change of a DAG wakes the queues topic; only a reset does.
	mux.SetRefreshMode(sse.TopicTypeQueues, sse.TopicRefreshModeOnDemand)
	var fetches atomic.Int64
	mux.RegisterFetcher(sse.TopicTypeQueues, func(context.Context, string) (any, error) {
		return map[string]any{"fetches": fetches.Add(1)}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	handler := sse.NewMultiplexHandler(mux, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?topic=queues%3A", nil).WithContext(ctx)
	go handler.HandleStream(httptest.NewRecorder(), req)
	require.Eventually(t, func() bool { return fetches.Load() == 1 }, 5*time.Second, 10*time.Millisecond)

	srv := &Server{sseMultiplexer: mux}
	srv.projectStreams = newProjectStreams(srv, &persisfile.ProjectStoreCache{}, nil)
	hub := sse.NewAppHub()
	// While the project streams are locked, the bridge holds the first
	// change it reads, so the burst outgrows its subscription.
	srv.projectStreams.mu.Lock()
	srv.bridgeAppEvents(ctx, hub.Subscribe)
	for i := range 64 {
		hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: fmt.Sprintf("d%d.yaml", i)})
	}
	srv.projectStreams.mu.Unlock()

	// The reset wakes the default project's queues topic both as a shared
	// queue and as a file-backed topic; the wakes may fetch apart.
	require.Eventually(t, func() bool { return fetches.Load() >= 2 }, 5*time.Second, 10*time.Millisecond,
		"the bridge stopped after the burst")
}

// A burst of file changes that dropped the bridge's subscription may have
// changed the queues every project shares, so the queue topics of every
// project read again, not only the default project's.
func TestAppEventBridgeResetWakesSharedQueues(t *testing.T) {
	t.Parallel()
	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(sse.TopicTypeQueues, sse.TopicRefreshModeOnDemand)
	var fetches atomic.Int64
	mux.RegisterFetcher(sse.TopicTypeQueues, func(context.Context, string) (any, error) {
		return map[string]any{"fetches": fetches.Add(1)}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	inInfra := func(ctx context.Context, _ url.Values) (string, context.Context, error) {
		return "id-infra", ctx, nil
	}
	handler := sse.NewMultiplexHandler(mux, nil, inInfra)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?project=infra&topic=queues%3A", nil).WithContext(ctx)
	go handler.HandleStream(httptest.NewRecorder(), req)
	require.Eventually(t, func() bool { return fetches.Load() == 1 }, 5*time.Second, 10*time.Millisecond)

	srv := &Server{sseMultiplexer: mux}
	srv.projectStreams = newProjectStreams(srv, &persisfile.ProjectStoreCache{}, nil)
	hub := sse.NewAppHub()
	// While the project streams are locked, the bridge holds the first
	// change it reads, so the burst outgrows its subscription.
	srv.projectStreams.mu.Lock()
	srv.bridgeAppEvents(ctx, hub.Subscribe)
	for i := range 64 {
		hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: fmt.Sprintf("d%d.yaml", i)})
	}
	srv.projectStreams.mu.Unlock()

	require.Eventually(t, func() bool { return fetches.Load() == 2 }, 5*time.Second, 10*time.Millisecond,
		"the project's queue topic did not read again after the burst")
}
