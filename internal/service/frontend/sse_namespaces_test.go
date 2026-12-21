// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A stream authenticates its caller again with the credentials it opened
// with, so a revoked credential stops its namespace topics once the last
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

// A remote dag topic follows a role change of the stream's caller once the
// stream authenticates the caller again, as a local dag topic does.
func TestRemoteStreamRedactionRefreshesCaller(t *testing.T) {
	t.Parallel()
	var role atomic.Value
	role.Store(authmodel.RoleDeveloper)
	caller, opened := openStreamCaller(t, func() *authmodel.User {
		return &authmodel.User{ID: "u1", Role: role.Load().(authmodel.Role), AuthProvider: authmodel.AuthProviderCloud}
	})
	srv := &Server{apiV1: &apiv1.API{}}
	payload := []byte(`{"dag":{"env":["TOKEN=secret"]}}`)

	got, err := srv.redactRemoteStreamDAG(opened, payload)
	require.NoError(t, err)
	assert.Contains(t, string(got), "TOKEN=secret")

	role.Store(authmodel.RoleViewer)
	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	got, err = srv.redactRemoteStreamDAG(opened, payload)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "secret")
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

// The store cache records a closed namespace released once it has told the
// streams, so the namespace's watch stops at once. Ending the namespace's
// topics waits for their fetches, so a stalled fetch must not hold up the
// cache.
func TestClosedNamespaceEndsTopicsApart(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	ended := make(chan error, 1)
	var halted atomic.Bool
	streams := newNamespaceStreams(nil, &persisfile.NamespaceStoreCache{}, nil)
	streams.watches["id-infra"] = &namespaceWatch{
		namespace: namespace.Namespace{ID: "id-infra", Name: "infra"},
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
	assert.EqualError(t, <-ended, `namespace "infra" not found`)
}

// A namespace's file changes keep waking its topics after a burst that the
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

// The default namespace's topics keep their wakes after a burst of file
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
	srv.namespaceStreams = newNamespaceStreams(srv, &persisfile.NamespaceStoreCache{}, nil)
	hub := sse.NewAppHub()
	// While the namespace streams are locked, the bridge holds the first
	// change it reads, so the burst outgrows its subscription.
	srv.namespaceStreams.mu.Lock()
	srv.bridgeAppEvents(ctx, hub.Subscribe)
	for i := range 64 {
		hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: fmt.Sprintf("d%d.yaml", i)})
	}
	srv.namespaceStreams.mu.Unlock()

	// The reset wakes the default namespace's queues topic both as a shared
	// queue and as a file-backed topic; the wakes may fetch apart.
	require.Eventually(t, func() bool { return fetches.Load() >= 2 }, 5*time.Second, 10*time.Millisecond,
		"the bridge stopped after the burst")
}

// A burst of file changes that dropped the bridge's subscription may have
// changed the queues every namespace shares, so the queue topics of every
// namespace read again, not only the default namespace's.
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
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?namespace=infra&topic=queues%3A", nil).WithContext(ctx)
	go handler.HandleStream(httptest.NewRecorder(), req)
	require.Eventually(t, func() bool { return fetches.Load() == 1 }, 5*time.Second, 10*time.Millisecond)

	srv := &Server{sseMultiplexer: mux}
	srv.namespaceStreams = newNamespaceStreams(srv, &persisfile.NamespaceStoreCache{}, nil)
	hub := sse.NewAppHub()
	// While the namespace streams are locked, the bridge holds the first
	// change it reads, so the burst outgrows its subscription.
	srv.namespaceStreams.mu.Lock()
	srv.bridgeAppEvents(ctx, hub.Subscribe)
	for i := range 64 {
		hub.Publish(sse.AppEvent{Type: sse.AppEventTypeDAGChanged, FileName: fmt.Sprintf("d%d.yaml", i)})
	}
	srv.namespaceStreams.mu.Unlock()

	require.Eventually(t, func() bool { return fetches.Load() == 2 }, 5*time.Second, 10*time.Millisecond,
		"the namespace's queue topic did not read again after the burst")
}
