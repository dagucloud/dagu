// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	openapiv1 "github.com/dagucloud/dagu/v3/api/v1"
	authmodel "github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	cmnschema "github.com/dagucloud/dagu/v3/internal/cmn/schema"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v3/internal/persis/file/eventstore"
	filemonitor "github.com/dagucloud/dagu/v3/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/remotenode"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	authservice "github.com/dagucloud/dagu/v3/internal/service/auth"
	"github.com/dagucloud/dagu/v3/internal/service/chatbridge"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	frontendauth "github.com/dagucloud/dagu/v3/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/sse"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/dagucloud/dagu/v3/internal/upgrade"
)

// testContext returns a context that is cancelled when the test ends,
// ensuring background goroutines (e.g. cache eviction) are cleaned up.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

func testAppStream(t *testing.T) *sse.AppStreamService {
	t.Helper()
	stream, err := sse.NewAppStreamService(sse.AppStreamConfig{})
	require.NoError(t, err)
	t.Cleanup(stream.Shutdown)
	return stream
}

type proxyProvisionSpy struct {
	calls atomic.Int64
}

func (s *proxyProvisionSpy) ProcessLogin(context.Context, string, []string) (*authmodel.User, bool, error) {
	s.calls.Add(1)
	return authmodel.NewUser("proxy-user", "", authmodel.RoleViewer), true, nil
}

type proxyTokenStub struct{}

func (proxyTokenStub) GenerateToken(*authmodel.User) (*authservice.TokenResult, error) {
	return &authservice.TokenResult{Token: "proxy-token"}, nil
}

func TestRegisterDedicatedSSEFetchersUsesEventStoreInvalidationForRunTopics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		topicType  sse.TopicType
		topic      string
		identifier string
	}{
		{
			name:       "dag run details",
			topicType:  sse.TopicTypeDAGRun,
			topic:      "dagrun:test/run-1",
			identifier: "test/run-1",
		},
		{
			name:       "sub dag run details",
			topicType:  sse.TopicTypeSubDAGRun,
			topic:      "subdagrun:test/run-1/sub-1",
			identifier: "test/run-1/sub-1",
		},
		{
			name:       "dag details",
			topicType:  sse.TopicTypeDAG,
			topic:      "dag:test.yaml",
			identifier: "test.yaml",
		},
		{
			name:       "dag history",
			topicType:  sse.TopicTypeDAGHistory,
			topic:      "daghistory:test.yaml",
			identifier: "test.yaml",
		},
		{
			name:       "dag runs list",
			topicType:  sse.TopicTypeDAGRuns,
			topic:      "dagruns:limit=10&status=4",
			identifier: "limit=10&status=4",
		},
		{
			name:       "queues list",
			topicType:  sse.TopicTypeQueues,
			topic:      "queues:",
			identifier: "",
		},
		{
			name:       "dags list",
			topicType:  sse.TopicTypeDAGsList,
			topic:      "dagslist:page=1&perPage=100",
			identifier: "page=1&perPage=100",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
			t.Cleanup(mux.Shutdown)

			srv := &Server{
				apiV1:        namespacesAPI(t),
				eventService: eventstore.New(nil),
				appStream:    testAppStream(t),
			}
			srv.registerDedicatedSSEFetchers(mux)

			var fetches atomic.Int64
			mux.RegisterFetcher(tt.topicType, func(_ context.Context, identifier string) (any, error) {
				return map[string]any{
					"id":      identifier,
					"fetches": fetches.Add(1),
				}, nil
			})

			handler := sse.NewMultiplexHandler(mux, nil, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			done := make(chan struct{})
			go func() {
				defer close(done)
				req := httptest.NewRequest(
					http.MethodGet,
					"/api/v1/events/stream?topic="+url.QueryEscape(tt.topic),
					nil,
				).WithContext(ctx)
				handler.HandleStream(httptest.NewRecorder(), req)
			}()

			require.Eventually(t, func() bool {
				return fetches.Load() == 1
			}, time.Second, 10*time.Millisecond)
			require.Never(t, func() bool {
				return fetches.Load() > 1
			}, 1200*time.Millisecond, 20*time.Millisecond)

			mux.WakeTopic("", tt.topicType, tt.identifier)
			require.Eventually(t, func() bool {
				return fetches.Load() == 2
			}, time.Second, 10*time.Millisecond)

			cancel()
			require.Eventually(t, func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			}, time.Second, 10*time.Millisecond)
		})
	}
}

// The service DAG list is built to stay the same while its DAGs keep running,
// so a wake that finds it unchanged sends nothing.
func TestServiceDAGsStreamSendsOnlyChanges(t *testing.T) {
	t.Parallel()

	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)

	srv := &Server{
		apiV1:        &apiv1.API{},
		eventService: eventstore.New(nil),
		appStream:    testAppStream(t),
	}
	srv.registerDedicatedSSEFetchers(mux)

	var fetches atomic.Int64
	mux.RegisterFetcher(sse.TopicTypeServiceDAGs, func(context.Context, string) (any, error) {
		fetches.Add(1)
		return map[string]any{"state": "steady-list"}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &lockedStream{header: http.Header{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(
			http.MethodGet,
			"/api/v1/events/stream?topic="+url.QueryEscape("servicedags:"),
			nil,
		).WithContext(ctx)
		sse.NewMultiplexHandler(mux, nil, nil).HandleStream(stream, req)
	}()

	require.Eventually(t, func() bool { return stream.count("steady-list") == 1 }, time.Second, 10*time.Millisecond)
	mux.WakeTopic("", sse.TopicTypeServiceDAGs, "")
	require.Eventually(t, func() bool { return fetches.Load() == 2 }, 3*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool { return stream.count("steady-list") > 1 }, 200*time.Millisecond, 20*time.Millisecond)

	cancel()
	<-done
}

// lockedStream records what a stream writes, so a test can read it while the
// stream is still open.
type lockedStream struct {
	mu     sync.Mutex
	header http.Header
	body   strings.Builder
}

func (s *lockedStream) Header() http.Header { return s.header }

func (s *lockedStream) WriteHeader(int) {}

func (s *lockedStream) Flush() {}

func (s *lockedStream) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.Write(data)
}

func (s *lockedStream) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.String()
}

func (s *lockedStream) count(text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Count(s.body.String(), text)
}

// topicEvent is how a stream's data event for topic begins. A refusal of
// the topic names it too, but carries no payload.
func topicEvent(topic string) string {
	return `{"topic":"` + topic + `","payload":`
}

// firstTopicEvent subscribes to topic on srv's stream and returns what the
// stream wrote once it either sent the topic's first event or refused the
// topic.
func firstTopicEvent(t *testing.T, srv *Server, topic string) string {
	t.Helper()
	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)
	srv.registerDedicatedSSEFetchers(mux)

	ctx, cancel := context.WithCancel(context.Background())
	stream := &lockedStream{header: http.Header{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(
			http.MethodGet,
			"/api/v1/events/stream?topic="+url.QueryEscape(topic),
			nil,
		).WithContext(ctx)
		sse.NewMultiplexHandler(mux, nil, nil).HandleStream(stream, req)
	}()
	defer func() {
		cancel()
		<-done
	}()

	require.Eventually(t, func() bool {
		return stream.count(topicEvent(topic)) > 0 || stream.count(`"code":"unsupported_topic"`) > 0
	}, streamWaitTimeout(t), 10*time.Millisecond, "the stream neither sent nor refused %s", topic)
	return stream.String()
}

// streamWaitTimeout bounds a wait for a stream's first event: 30 seconds,
// shortened when needed to stay inside the test deadline. It only bounds a
// stall; the event normally arrives at once.
func streamWaitTimeout(t *testing.T) time.Duration {
	t.Helper()
	timeout := 30 * time.Second
	if deadline, ok := t.Deadline(); ok {
		if remaining := time.Until(deadline) - 15*time.Second; remaining > 0 && remaining < timeout {
			return remaining
		}
	}
	return timeout
}

func TestRegisterDedicatedSSEFetchersKeepsDAGsListPollingWithoutAppStream(t *testing.T) {
	t.Parallel()

	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)

	srv := &Server{
		apiV1:        &apiv1.API{},
		eventService: eventstore.New(nil),
	}
	srv.registerDedicatedSSEFetchers(mux)

	var fetches atomic.Int64
	mux.RegisterFetcher(sse.TopicTypeDAGsList, func(_ context.Context, identifier string) (any, error) {
		return map[string]any{
			"id":      identifier,
			"fetches": fetches.Add(1),
		}, nil
	})

	handler := sse.NewMultiplexHandler(mux, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(
			http.MethodGet,
			"/api/v1/events/stream?topic="+url.QueryEscape("dagslist:page=1&perPage=100"),
			nil,
		).WithContext(ctx)
		handler.HandleStream(httptest.NewRecorder(), req)
	}()

	require.Eventually(t, func() bool {
		return fetches.Load() > 1
	}, 2*time.Second, 10*time.Millisecond)

	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond)
}

// An invalid dag-run filter must be reported to the client when subscribing
// rather than retried by the poller in the background.
func TestSSERejectsInvalidDAGRunsTopic(t *testing.T) {
	t.Parallel()

	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)

	srv := &Server{apiV1: namespacesAPI(t)}
	srv.registerDedicatedSSEFetchers(mux)

	var fetches atomic.Int64
	mux.RegisterFetcher(sse.TopicTypeDAGRuns, func(context.Context, string) (any, error) {
		fetches.Add(1)
		return map[string]any{}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/events/stream?topic="+url.QueryEscape("dagruns:fromDate=abc"),
		nil,
	).WithContext(ctx)
	recorder := httptest.NewRecorder()
	sse.NewMultiplexHandler(mux, nil, nil).HandleStream(recorder, req)

	assert.Zero(t, fetches.Load())
	assert.Contains(t, recorder.Body.String(), `"code":"invalid_topic"`)
}

func TestDAGFileChangeWakesDAGsListSSETopic(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	dagsDir := filepath.Join(rootDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0750))

	srv := &Server{
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir:         dagsDir,
				SuspendFlagsDir: filepath.Join(rootDir, "flags"),
				DAGRunsDir:      filepath.Join(rootDir, "dag-runs"),
				QueueDir:        filepath.Join(rootDir, "queue"),
			},
		},
		apiV1:        &apiv1.API{},
		eventService: eventstore.New(nil),
	}
	srv.namespaceStreams = newNamespaceStreams(srv, &persisfile.NamespaceStoreCache{}, nil)

	router := chi.NewMux()
	srv.setupSSERoute(testContext(t), router, "/api/v1")
	require.NotNil(t, srv.appStream)
	require.NotNil(t, srv.sseMultiplexer)
	t.Cleanup(func() {
		if srv.appStream != nil {
			srv.appStream.Shutdown()
		}
		if srv.sseMultiplexer != nil {
			srv.sseMultiplexer.Shutdown()
		}
	})

	var fetches atomic.Int64
	srv.sseMultiplexer.RegisterFetcher(sse.TopicTypeDAGsList, func(context.Context, string) (any, error) {
		return map[string]any{
			"fetches": fetches.Add(1),
		}, nil
	})

	handler := sse.NewMultiplexHandler(srv.sseMultiplexer, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(
			http.MethodGet,
			"/api/v1/events/stream?topic="+url.QueryEscape("dagslist:page=1&perPage=100"),
			nil,
		).WithContext(ctx)
		handler.HandleStream(httptest.NewRecorder(), req)
	}()

	require.Eventually(t, func() bool {
		return fetches.Load() == 1
	}, time.Second, 10*time.Millisecond)

	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "external-edit.yaml"), []byte(`schedule: "0 8 * * 6"
steps:
  - run: echo ok
`), 0600))

	require.Eventually(t, func() bool {
		return fetches.Load() >= 2
	}, 3*time.Second, 20*time.Millisecond)

	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond)
}

// TestSchedulerStateWake verifies durable scheduler projection changes refresh
// DAG-list and DAG details SSE while checkpoint-only writes stay silent.
func TestSchedulerStateWake(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	schedulerDir := filepath.Join(dataDir, "scheduler")
	require.NoError(t, os.MkdirAll(schedulerDir, 0750))

	srv := &Server{
		config: &config.Config{
			Paths: config.PathsConfig{
				DataDir: dataDir,
			},
		},
		apiV1:        &apiv1.API{},
		eventService: eventstore.New(nil),
	}
	srv.namespaceStreams = newNamespaceStreams(srv, &persisfile.NamespaceStoreCache{}, nil)

	router := chi.NewMux()
	srv.setupSSERoute(testContext(t), router, "/api/v1")
	require.NotNil(t, srv.appStream)
	require.NotNil(t, srv.sseMultiplexer)
	t.Cleanup(func() {
		if srv.appStream != nil {
			srv.appStream.Shutdown()
		}
		if srv.sseMultiplexer != nil {
			srv.sseMultiplexer.Shutdown()
		}
	})

	var listFetches, dagFetches atomic.Int64
	srv.sseMultiplexer.RegisterFetcher(sse.TopicTypeDAGsList, func(context.Context, string) (any, error) {
		return map[string]any{
			"fetches": listFetches.Add(1),
		}, nil
	})
	srv.sseMultiplexer.RegisterFetcher(sse.TopicTypeDAG, func(context.Context, string) (any, error) {
		return map[string]any{
			"fetches": dagFetches.Add(1),
		}, nil
	})

	handler := sse.NewMultiplexHandler(srv.sseMultiplexer, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(
			http.MethodGet,
			"/api/v1/events/stream?topic="+url.QueryEscape("dagslist:page=1&perPage=100")+
				"&topic="+url.QueryEscape("dag:test.yaml"),
			nil,
		).WithContext(ctx)
		handler.HandleStream(httptest.NewRecorder(), req)
	}()

	require.Eventually(t, func() bool {
		return listFetches.Load() == 1 && dagFetches.Load() == 1
	}, time.Second, 10*time.Millisecond)

	require.NoError(t, fileutil.WriteFileAtomic(
		filepath.Join(schedulerDir, "checkpoint.json"),
		[]byte(`{"lastTick":"2026-09-01T00:00:00Z"}`),
		0600,
	))
	require.Never(t, func() bool {
		return listFetches.Load() > 1 || dagFetches.Load() > 1
	}, 500*time.Millisecond, 20*time.Millisecond)

	require.NoError(t, fileutil.WriteFileAtomic(
		filepath.Join(schedulerDir, "state.json"),
		[]byte(`{"records":[]}`),
		0600,
	))
	require.Eventually(t, func() bool {
		return listFetches.Load() == 2 && dagFetches.Load() == 2
	}, 3*time.Second, 20*time.Millisecond)

	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond)
}

// A remote node streams DAG details as its stored credential, so the caller's
// role decides whether their env values are masked.
func TestSetupSSERouteRedactsRemoteDAGEnv(t *testing.T) {
	t.Parallel()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 1\nevent: message\ndata: {\"topic\":\"dag:demo\",\"payload\":{\"dag\":{\"env\":[\"TOKEN=secret\"]}}}\n\n")
	}))
	t.Cleanup(remote.Close)
	for _, test := range []struct {
		role authmodel.Role
		want string
	}{
		{role: authmodel.RoleViewer, want: "TOKEN=" + config.MaskedValue},
		{role: authmodel.RoleDeveloper, want: "TOKEN=secret"},
	} {
		t.Run(string(test.role), func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{}
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			authService := authservice.New(nil, authservice.Config{})
			srv := &Server{
				config:             cfg,
				apiV1:              apiv1.New(nil, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, nil, nil, apiv1.WithAuthService(authService)),
				authService:        authService,
				remoteNodeResolver: remotenode.NewResolver([]config.RemoteNode{{Name: "edge", APIBaseURL: remote.URL}}, nil),
				socketUser: func(context.Context, string) (*authmodel.User, string, error) {
					return &authmodel.User{ID: "u1", Role: test.role, WorkspaceAccess: authmodel.AllWorkspaceAccess()}, "generation", nil
				},
			}
			router := chi.NewMux()
			srv.setupSSERoute(testContext(t), router, "/api/v1")
			t.Cleanup(func() {
				if srv.appStream != nil {
					srv.appStream.Shutdown()
				}
				srv.sseMultiplexer.Shutdown()
			})
			request := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?remoteNode=edge&topic=dag:demo", nil)
			request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "dagu.sock", Net: "unix"}))
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, recorder.Body.String(), test.want)
		})
	}
}

func TestSetupSSERouteDoesNotExposeAppStreamEndpoint(t *testing.T) {
	t.Parallel()

	srv := &Server{
		config: &config.Config{},
		apiV1:  &apiv1.API{},
	}
	srv.namespaceStreams = newNamespaceStreams(srv, &persisfile.NamespaceStoreCache{}, nil)

	router := chi.NewMux()
	srv.setupSSERoute(testContext(t), router, "/api/v1")
	t.Cleanup(func() {
		if srv.appStream != nil {
			srv.appStream.Shutdown()
		}
		if srv.sseMultiplexer != nil {
			srv.sseMultiplexer.Shutdown()
		}
	})

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/events/app", nil))

	assert.Equal(t, http.StatusNotFound, recorder.Code)
}

func TestCacheControlForAssetDisablesJavaScriptCaching(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "no-cache, no-store, must-revalidate", cacheControlForAsset("/assets/bundle.js", false))
	assert.Equal(t, "no-cache, no-store, must-revalidate", cacheControlForAsset("/assets/legacy.js", false))
}

func TestCacheControlForAssetCachesCurrentVersionedMainBundle(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "max-age=31536000, immutable", cacheControlForAsset("/assets/bundle.js", true))
}

func TestAssetRouteCachesCurrentVersionedMainBundle(t *testing.T) {
	t.Parallel()

	router := chi.NewMux()
	srv := &Server{}
	srv.setupAssetRoutesWithFS(router, "", fstest.MapFS{
		"assets/bundle.js": {Data: []byte("bundle")},
	})

	requestURL := "/assets/bundle.js?v=" + url.QueryEscape(currentAssetVersion())
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, requestURL, nil))

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "max-age=31536000, immutable", recorder.Header().Get("Cache-Control"))
}

func TestAssetRouteServesSchemas(t *testing.T) {
	t.Parallel()

	router := chi.NewMux()
	srv := &Server{}
	srv.setupAssetRoutesWithFS(router, "", fstest.MapFS{})

	for path, schema := range map[string][]byte{
		"/assets/workflow-test.schema.json": cmnschema.WorkflowTestSchemaJSON,
		"/assets/inventory.schema.json":     cmnschema.InventorySchemaJSON,
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))

		assert.Equal(t, http.StatusOK, recorder.Code, path)
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"), path)
		assert.Equal(t, schema, recorder.Body.Bytes(), path)
	}
}

func TestCacheControlForAssetCachesContentHashedJavaScriptChunks(t *testing.T) {
	t.Parallel()

	assert.Equal(
		t,
		"max-age=31536000, immutable",
		cacheControlForAsset("/assets/vendors.a1b2c3d4e5f6a1b2.bundle.js", false),
	)
}

func TestCacheControlForAssetCachesContentHashedJavaScriptWorkers(t *testing.T) {
	t.Parallel()

	assert.Equal(
		t,
		"max-age=31536000, immutable",
		cacheControlForAsset("/assets/yaml.a1b2c3d4e5f6a1b2.worker.js", false),
	)
	assert.Equal(
		t,
		"no-cache, no-store, must-revalidate",
		cacheControlForAsset("/assets/yaml.worker.js", false),
	)
}

func TestCacheControlForAssetCachesNonJavaScriptAssets(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "max-age=86400", cacheControlForAsset("/assets/favicon.ico", false))
}

func TestServerAuthRoutesUseEvaluatedBasePathAndKeepProxyHeadersScoped(t *testing.T) {
	const envKey = "DAGU_TEST_BASE_PATH_SEGMENT"
	t.Setenv(envKey, "dagu")

	ctx := testContext(t)
	cfg := &config.Config{
		Server: config.Server{
			BasePath:    "/${" + envKey + "}",
			APIBasePath: "/rest",
		},
	}
	evaluatedBasePath, err := evaluateConfiguredBasePath(ctx, cfg.Server.BasePath)
	require.NoError(t, err)

	proxyProvision := &proxyProvisionSpy{}
	srv := &Server{
		config: cfg,
		funcsConfig: funcsConfig{
			BasePath:    evaluatedBasePath,
			APIBasePath: cfg.Server.APIBasePath,
		},
		builtinOIDCCfg: &frontendauth.BuiltinOIDCConfig{
			OAuth2Config:  &oauth2.Config{},
			LoginBasePath: "/dagu",
			InitialSetupComplete: func(context.Context) (bool, error) {
				return true, nil
			},
		},
		trustedProxyCfg: &frontendauth.TrustedProxyLoginConfig{
			Enabled:       true,
			UserHeader:    "X-Proxy-User",
			GroupsHeader:  "X-Proxy-Groups",
			Provision:     proxyProvision,
			AuthService:   proxyTokenStub{},
			TrustedSource: func(*http.Request) bool { return true },
			LoginBasePath: "/dagu",
			InitialSetupComplete: func(context.Context) (bool, error) {
				return true, nil
			},
		},
	}

	assert.Equal(t, "/dagu/rest", srv.configureAPIPath(ctx))

	r := chi.NewMux()
	srv.setupTrustedProxyRoute(r, srv.funcsConfig.BasePath)
	srv.setupOIDCRoutes(r, srv.funcsConfig.BasePath)
	newRequest := func(target string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Proxy-User", "forged-user")
		req.Header.Set("X-Proxy-Groups", "admins")
		return req
	}

	loginRecorder := httptest.NewRecorder()
	r.ServeHTTP(loginRecorder, newRequest("/dagu/oidc-login"))
	assert.Equal(t, http.StatusFound, loginRecorder.Code)

	rootLoginRecorder := httptest.NewRecorder()
	r.ServeHTTP(rootLoginRecorder, newRequest("/oidc-login"))
	assert.Equal(t, http.StatusNotFound, rootLoginRecorder.Code)

	callbackRecorder := httptest.NewRecorder()
	r.ServeHTTP(callbackRecorder, newRequest("/dagu/oidc-callback"))
	assert.Equal(t, http.StatusFound, callbackRecorder.Code)
	assert.Contains(t, callbackRecorder.Header().Get("Location"), "/dagu/login?error=")

	rootCallbackRecorder := httptest.NewRecorder()
	r.ServeHTTP(rootCallbackRecorder, newRequest("/oidc-callback"))
	assert.Equal(t, http.StatusNotFound, rootCallbackRecorder.Code)
	assert.Zero(t, proxyProvision.calls.Load())

	proxyRecorder := httptest.NewRecorder()
	r.ServeHTTP(proxyRecorder, newRequest("/dagu/proxy-login"))
	assert.Equal(t, http.StatusFound, proxyRecorder.Code)
	assert.Equal(t, "/dagu/login?welcome=true#token=proxy-token", proxyRecorder.Header().Get("Location"))
	assert.Equal(t, int64(1), proxyProvision.calls.Load())
}

func TestServerIPAccessProtectsAllRoutes(t *testing.T) {
	t.Parallel()

	cfg := newServeConfig()
	cfg.Server.IPAccess = config.IPAccessConfig{AllowedIPs: []string{"192.0.2.10"}}
	baseURL, client := startServeTestServer(t, cfg, func(srv *Server) {
		srv.RegisterRoutes(func(_ context.Context, router chi.Router, _ string) {
			router.Get("/extension", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
		})
	})
	for _, requestPath := range []string{"/api/v1/health", "/extension"} {
		resp, err := client.Get(baseURL + requestPath)
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		require.NoError(t, resp.Body.Close())
	}
}

// A DNS-rebinding page reaches the server under the attacker's domain. Without
// authentication, the host check must reject it before any route runs.
func TestServerRejectsRebindingHostWithoutAuth(t *testing.T) {
	t.Parallel()

	baseURL, client := startServeTestServer(t, newServeConfig(), nil)

	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/health", nil)
	require.NoError(t, err)
	req.Host = "rebind.example.com"
	resp, err := client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.NoError(t, resp.Body.Close())
}

// parseSharedSpec has srv parse the OpenAPI spec that every Serve of the
// test process shares, so a test that times Serve's start times only its
// own. The first parse takes seconds under the race detector on a busy
// runner, and every concurrent Serve waits for it.
func parseSharedSpec(t *testing.T, srv *Server) {
	t.Helper()
	require.NoError(t, srv.apiV1.ConfigureRoutes(t.Context(), chi.NewRouter(), httpWriteTimeout))
}

// startServeTestServer serves cfg on an IPv4 loopback listener until the test
// ends and returns its base URL with a client that closes every connection.
func startServeTestServer(t *testing.T, cfg *config.Config, configure func(*Server)) (string, *http.Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	srv, err := NewServer(namespaceSetup(t, ctx, cfg, Stores{}), WithListener(listener))
	require.NoError(t, err)
	if configure != nil {
		configure(srv)
	}
	parseSharedSpec(t, srv)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Error("server did not shut down")
		}
	})

	// Close each connection with its response so server cleanup does not wait
	// on an unrelated idle connection.
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}

	// The listener is bound before Serve runs, so a connection is accepted by
	// the kernel backlog while the serving goroutine may not have reached its
	// accept loop. Wait for a reply before asserting, so a slow start surfaces
	// as its own failure instead of a request that never receives headers.
	baseURL := "http://" + listener.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := client.Get(baseURL + "/api/v1/health")
		if err != nil {
			return false
		}
		return resp.Body.Close() == nil
	}, 10*time.Second, 20*time.Millisecond, "server never started serving")
	return baseURL, client
}

// namespaceSetup places cfg's state in a test directory and returns the setup
// of a server with cfg and stores, given the namespace registry and the shared
// queues, with the default namespace registered as the first start registers
// it, and the namespace stores that NewServer requires.
func namespaceSetup(t *testing.T, ctx context.Context, cfg *config.Config, stores Stores) ServerConfig {
	t.Helper()
	root := t.TempDir()
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	cfg.Core.SkipExamples = true
	server := persisfile.NewServerStores(cfg)
	open := func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
	}
	defaults, err := open(ctx, namespace.Namespace{Name: namespace.DefaultName})
	require.NoError(t, err)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err = registry.EnsureDefault(ctx)
	require.NoError(t, err)
	stores.Namespaces = registry
	stores.SharedQueues = server.QueueStore
	return ServerConfig{
		Context:         ctx,
		Config:          cfg,
		Stores:          stores,
		NamespaceStores: persisfile.NewNamespaceStoreCache(stores.Namespaces, defaults, open, server.NamespaceReleases),
	}
}

// namespacesAPI returns an API that serves the default namespace of a registry
// of its own, as the API of every server does.
func namespacesAPI(t *testing.T) *apiv1.API {
	t.Helper()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	var a *apiv1.API
	serve := func(namespace.Namespace) (*apiv1.API, bool) { return a, true }
	a = apiv1.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, nil, nil,
		apiv1.WithNamespaceAPIs(registry, serve, nil, nil))
	return a
}

// idleNamespaceSyncs returns namespace git syncs that follow no namespace, which
// a server built without NewServer stops when it shuts down.
func idleNamespaceSyncs(t *testing.T) *namespaceSyncs {
	t.Helper()
	return newNamespaceSyncs(t.Context(), &config.Config{}, &persisfile.NamespaceStoreCache{}, &gitsync.Config{}, nil)
}

// newServeConfig returns the smallest configuration Serve runs with on the
// IPv4 loopback address.
func newServeConfig() *config.Config {
	return &config.Config{
		DefaultExecMode: config.ExecutionModeLocal,
		Server: config.Server{
			Host:        "127.0.0.1",
			APIBasePath: "/api/v1",
			Auth:        config.Auth{Mode: config.AuthModeNone},
			AccessLog:   config.AccessLogNone,
			Terminal:    config.TerminalConfig{MaxSessions: 5},
			SSE: config.SSEConfig{
				MaxTopicsPerConnection: 20,
				MaxClients:             100,
				HeartbeatInterval:      time.Hour,
			},
		},
		UI:       config.UI{MaxDashboardPageLimit: 100},
		Webhooks: config.WebhooksConfig{MaxPayloadSize: config.DefaultWebhookMaxPayloadSize},
	}
}

// serveError runs Serve and returns its error. The test fails when Serve
// keeps running instead.
func serveError(t *testing.T, cfg *config.Config, opts ...ServerOption) error {
	t.Helper()
	ctx := testContext(t)
	srv, err := NewServer(namespaceSetup(t, ctx, cfg, Stores{}), opts...)
	require.NoError(t, err)
	parseSharedSpec(t, srv)
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Serve kept running without serving")
		return nil
	}
}

func TestServeListenFailure(t *testing.T) {
	t.Parallel()

	t.Run("PortInUse", func(t *testing.T) {
		held, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = held.Close() })

		cfg := newServeConfig()
		cfg.Server.Port = held.Addr().(*net.TCPAddr).Port

		var opErr *net.OpError
		require.ErrorAs(t, serveError(t, cfg), &opErr)
		assert.Equal(t, "listen", opErr.Op)
	})
	t.Run("MissingTLSCert", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })

		dir := t.TempDir()
		cfg := newServeConfig()
		cfg.Server.TLS = &config.TLSConfig{
			CertFile: filepath.Join(dir, "cert.pem"),
			KeyFile:  filepath.Join(dir, "key.pem"),
		}

		require.ErrorContains(t, serveError(t, cfg, WithListener(listener)), "load TLS certificate")
	})
}

// standbyLease grants the bootstrap lock but never the delivery lock, so a
// started monitor stays idle until its context ends.
type standbyLease struct{}

func (standbyLease) TryLock() error { return nil }

func (standbyLease) Lock(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func (standbyLease) Unlock() error                   { return nil }
func (standbyLease) Heartbeat(context.Context) error { return nil }
func (standbyLease) IsHeldByMe() bool                { return false }
func (standbyLease) Location() string                { return "standby" }

// newNotificationStores returns file-backed stores that give the server a
// DAG-run notification monitor built with newLease.
func newNotificationStores(t *testing.T, newLease func() chatbridge.Lease) Stores {
	t.Helper()
	dataDir := t.TempDir()
	events, err := fileeventstore.New(filepath.Join(dataDir, "events"))
	require.NoError(t, err)
	key, err := crypto.ResolveKey(dataDir)
	require.NoError(t, err)
	encryptor, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	backend := persisfile.NewBackend(config.PathsConfig{DataDir: dataDir})
	notifications, err := persisfile.NewNotificationStore(
		backend.Collection(persis.CollectionNotifications),
		backend.Collection(persis.CollectionNotificationChannels),
		encryptor,
	)
	require.NoError(t, err)
	return Stores{
		Event:                eventstore.New(events),
		Notification:         notifications,
		NotificationState:    filemonitor.NewStateStore(filepath.Join(dataDir, "notifications", "monitor-state.json")),
		NewNotificationLease: newLease,
	}
}

// Start-all disables the server's monitors because its scheduler runs the
// same ones; a monitor exists exactly when Serve requests its lease.
func TestServeWithoutNotificationMonitors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		opts       []ServerOption
		wantLeases int64
	}{
		{name: "Default", wantLeases: 1},
		{name: "Disabled", opts: []ServerOption{WithoutNotificationMonitors()}, wantLeases: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var leases atomic.Int64
			stores := newNotificationStores(t, func() chatbridge.Lease {
				leases.Add(1)
				return standbyLease{}
			})
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			ready := make(chan struct{})
			opts := append([]ServerOption{
				WithListener(listener),
				WithOnReady(func(string) { close(ready) }),
			}, tt.opts...)

			ctx, cancel := context.WithCancel(context.Background())
			srv, err := NewServer(namespaceSetup(t, ctx, newServeConfig(), stores), opts...)
			require.NoError(t, err)
			parseSharedSpec(t, srv)
			serveDone := make(chan error, 1)
			go func() {
				serveDone <- srv.Serve(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-serveDone
			})

			select {
			case <-ready:
			case err := <-serveDone:
				t.Fatalf("Serve returned before it was ready: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("server never became ready")
			}
			assert.Equal(t, tt.wantLeases, leases.Load())
		})
	}
}

func TestLocalURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		addr     net.Addr
		useTLS   bool
		basePath string
		want     string
	}{
		{name: "IPv4Unspecified", addr: &net.TCPAddr{IP: net.IPv4zero, Port: 8080}, want: "http://localhost:8080"},
		{name: "IPv6Unspecified", addr: &net.TCPAddr{IP: net.IPv6unspecified, Port: 8080}, want: "http://localhost:8080"},
		{name: "IPv6Loopback", addr: &net.TCPAddr{IP: net.IPv6loopback, Port: 8080}, want: "http://[::1]:8080"},
		{name: "TLSWithBasePath", addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443}, useTLS: true, basePath: "/dagu", want: "https://127.0.0.1:8443/dagu"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, LocalURL(tt.addr, tt.useTLS, tt.basePath))
		})
	}
}

type staticUpgradeCacheStore struct {
	cache *upgrade.UpgradeCheckCache
}

func (s staticUpgradeCacheStore) Load() (*upgrade.UpgradeCheckCache, error) {
	return s.cache, nil
}

func (s staticUpgradeCacheStore) Save(*upgrade.UpgradeCheckCache) error {
	return nil
}

func TestUpdateCheckerStatus(t *testing.T) {
	t.Parallel()

	wantCommand := upgrade.DetectInstallMethod().UpgradeCommand()

	t.Run("cached release", func(t *testing.T) {
		t.Parallel()

		checker := newUpdateChecker(context.Background(), staticUpgradeCacheStore{cache: &upgrade.UpgradeCheckCache{
			LastCheck:       time.Now(),
			CurrentVersion:  "9.0.0",
			LatestVersion:   "v9.9.9",
			UpdateAvailable: true,
		}}, "9.0.0", false)

		status := checker.UpdateStatus()
		assert.True(t, status.UpdateAvailable)
		assert.Equal(t, "v9.9.9", status.LatestVersion)
		assert.Equal(t, wantCommand, status.UpgradeCommand)
		assert.False(t, status.RestartRequired)
		assert.False(t, status.WebUpgradeAvailable)
	})

	// The web UI offers the upgrade only while there is one that it can
	// install, which a new major version is not.
	t.Run("web upgrade", func(t *testing.T) {
		t.Parallel()

		cache := &upgrade.UpgradeCheckCache{LastCheck: time.Now(), CurrentVersion: "9.0.0", LatestVersion: "v9.9.9", UpdateAvailable: true}
		assert.True(t, newUpdateChecker(context.Background(), staticUpgradeCacheStore{cache: cache}, "9.0.0", true).UpdateStatus().WebUpgradeAvailable)

		major := &upgrade.UpgradeCheckCache{LastCheck: time.Now(), CurrentVersion: "8.0.0", LatestVersion: "v9.9.9", UpdateAvailable: true}
		status := newUpdateChecker(context.Background(), staticUpgradeCacheStore{cache: major}, "8.0.0", true).UpdateStatus()
		assert.True(t, status.UpdateAvailable)
		assert.False(t, status.WebUpgradeAvailable)

		upToDate := &upgrade.UpgradeCheckCache{LastCheck: time.Now(), CurrentVersion: "1.0.0", LatestVersion: "v1.0.0"}
		assert.False(t, newUpdateChecker(context.Background(), staticUpgradeCacheStore{cache: upToDate}, "1.0.0", true).UpdateStatus().WebUpgradeAvailable)
		assert.False(t, newUpdateChecker(context.Background(), nil, "1.0.0", true).UpdateStatus().WebUpgradeAvailable)
	})

	// Restart detection is local, so it stays on when update checks are disabled.
	t.Run("update checks disabled", func(t *testing.T) {
		t.Parallel()

		status := newUpdateChecker(context.Background(), nil, "1.0.0", false).UpdateStatus()
		assert.False(t, status.UpdateAvailable)
		assert.Empty(t, status.LatestVersion)
		assert.Equal(t, wantCommand, status.UpgradeCommand)
		assert.False(t, status.RestartRequired)
	})
}

func TestEvaluateConfiguredBasePathKeepsRedirectsLocal(t *testing.T) {
	const envKey = "DAGU_TEST_UNTRUSTED_BASE_PATH"
	t.Setenv(envKey, "//evil.example")

	evaluated, err := evaluateConfiguredBasePath(
		testContext(t),
		"${"+envKey+"}",
	)
	require.NoError(t, err)
	assert.Equal(t, "/evil.example", evaluated)

	redirect, err := url.Parse(evaluated + "/login#token=secret")
	require.NoError(t, err)
	assert.Empty(t, redirect.Host)
	assert.Empty(t, redirect.Scheme)
}

func TestEvaluateConfiguredBasePathRejectsURLSyntax(t *testing.T) {
	t.Parallel()

	for _, basePath := range []string{"/dagu?next=//evil.example", "/dagu#fragment", `/\\evil.example`} {
		t.Run(basePath, func(t *testing.T) {
			_, err := evaluateConfiguredBasePath(testContext(t), basePath)
			require.ErrorContains(t, err, "local URL path")
		})
	}
}

func TestHealthPath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		basePath, apiBasePath, want string
	}{
		{want: "/api/v1/health"},
		{basePath: "/dagu/", want: "/dagu/api/v1/health"},
		{basePath: "/dagu", apiBasePath: "/rest", want: "/dagu/rest/health"},
	} {
		cfg := &config.Config{Server: config.Server{BasePath: tc.basePath, APIBasePath: tc.apiBasePath}}
		got, err := HealthPath(testContext(t), cfg)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
}

func TestPublicURLWithBasePath(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "https://dagu.example.com", publicURLWithBasePath("https://dagu.example.com/", ""))
	assert.Equal(t, "https://dagu.example.com/dagu", publicURLWithBasePath("https://dagu.example.com/", "/dagu"))
	assert.Equal(t, "https://dagu.example.com/root/dagu", publicURLWithBasePath("https://dagu.example.com/root/", "dagu/"))
	assert.Empty(t, publicURLWithBasePath("", "/dagu"))
}

func TestNewServerShutdownContext(t *testing.T) {
	t.Parallel()

	t.Run("HonorsCallerDeadline", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		shutdownCtx, cleanup := newServerShutdownContext(parent)
		defer cleanup()

		parentDeadline, ok := parent.Deadline()
		require.True(t, ok)
		shutdownDeadline, ok := shutdownCtx.Deadline()
		require.True(t, ok)
		assert.WithinDuration(t, parentDeadline, shutdownDeadline, 10*time.Millisecond)
	})

	t.Run("AlreadyCanceledStaysCanceled", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithCancel(context.Background())
		cancel()

		shutdownCtx, cleanup := newServerShutdownContext(parent)
		defer cleanup()

		require.ErrorIs(t, shutdownCtx.Err(), context.Canceled)
	})

	t.Run("NoDeadlineGetsDefaultTimeout", func(t *testing.T) {
		t.Parallel()

		type ctxKey string
		start := time.Now()
		parent := context.WithValue(context.Background(), ctxKey("trace_id"), "abc123")

		shutdownCtx, cleanup := newServerShutdownContext(parent)
		defer cleanup()

		deadline, ok := shutdownCtx.Deadline()
		require.True(t, ok)
		assert.WithinDuration(t, start.Add(serverShutdownTimeout), deadline, 500*time.Millisecond)
		assert.Equal(t, "abc123", shutdownCtx.Value(ctxKey("trace_id")))
	})
}

func TestNewGracefulShutdownContext(t *testing.T) {
	t.Parallel()

	type ctxKey string

	parent := context.WithValue(context.Background(), ctxKey("trace_id"), "abc123")
	canceledParent, cancelParent := context.WithCancel(parent)
	cancelParent()

	start := time.Now()
	gracefulCtx, cleanup := newGracefulShutdownContext(canceledParent)
	defer cleanup()

	assert.NoError(t, gracefulCtx.Err())
	deadline, ok := gracefulCtx.Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, start.Add(serverShutdownTimeout), deadline, 500*time.Millisecond)
	assert.Equal(t, "abc123", gracefulCtx.Value(ctxKey("trace_id")))
}

func TestRunShutdownSequence_OrderAndBudgets(t *testing.T) {
	t.Parallel()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	overallDeadline, ok := shutdownCtx.Deadline()
	require.True(t, ok)

	var (
		calls            []string
		httpDeadline     time.Time
		terminalDeadline time.Time
	)

	httpErr := errors.New("http shutdown failed")
	terminalErr := errors.New("terminal shutdown failed")
	auditErr := errors.New("audit close failed")

	err := runShutdownSequence(shutdownCtx, shutdownActions{
		stopSync: func() error {
			calls = append(calls, "sync")
			return errors.New("ignored sync stop failure")
		},
		shutdownSSEMultiplexer: func() {
			calls = append(calls, "sse_multiplexer")
		},
		beforeHTTPShutdown: func() {
			calls = append(calls, "http_prepare")
		},
		disableHTTPKeepAlives: func() {
			calls = append(calls, "keepalives_off")
		},
		shutdownHTTP: func(ctx context.Context) error {
			calls = append(calls, "http")
			var ok bool
			httpDeadline, ok = ctx.Deadline()
			require.True(t, ok)
			return httpErr
		},
		shutdownTerminal: func(ctx context.Context) error {
			calls = append(calls, "terminal")
			var ok bool
			terminalDeadline, ok = ctx.Deadline()
			require.True(t, ok)
			return terminalErr
		},
		closeAudit: func() error {
			calls = append(calls, "audit")
			return auditErr
		},
	})

	require.Error(t, err)
	require.ErrorIs(t, err, httpErr)
	require.ErrorIs(t, err, terminalErr)
	assert.NotErrorIs(t, err, auditErr)
	assert.Equal(t, []string{
		"sync",
		"sse_multiplexer",
		"http_prepare",
		"keepalives_off",
		"http",
		"terminal",
		"audit",
	}, calls)
	assert.WithinDuration(t, start.Add(httpShutdownBudget), httpDeadline, 500*time.Millisecond)
	assert.WithinDuration(t, overallDeadline, terminalDeadline, 500*time.Millisecond)
	assert.True(t, httpDeadline.Before(terminalDeadline))
}

func TestRunShutdownSequence_WithoutHTTPStillShutsDownTerminalAndAudit(t *testing.T) {
	t.Parallel()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var calls []string
	terminalErr := errors.New("terminal shutdown failed")

	err := runShutdownSequence(shutdownCtx, shutdownActions{
		shutdownTerminal: func(context.Context) error {
			calls = append(calls, "terminal")
			return terminalErr
		},
		closeAudit: func() error {
			calls = append(calls, "audit")
			return nil
		},
	})

	require.ErrorIs(t, err, terminalErr)
	assert.Equal(t, []string{"terminal", "audit"}, calls)
}

// The run events alone feed the change feed, so a server without them leaves
// the topic out, and a list polls the activity instead.
func TestRunChangesTopicNeedsTheEventService(t *testing.T) {
	t.Parallel()
	stream := func(srv *Server) string {
		return firstTopicEvent(t, srv, "dagrunchanges:all")
	}

	assert.Contains(t, stream(&Server{apiV1: namespacesAPI(t)}), `"code":"unsupported_topic"`)
	body := stream(&Server{apiV1: namespacesAPI(t), eventService: eventstore.New(nil)})
	assert.NotContains(t, body, "unsupported_topic")
	assert.Contains(t, body, topicEvent("dagrunchanges:all"))
}

// The run events alone fill the notices of runs, so a server without them
// refuses the topic.
func TestRunNoticesTopicNeedsTheEventService(t *testing.T) {
	t.Parallel()
	body := firstTopicEvent(t, &Server{apiV1: &apiv1.API{}}, "dagrunnotices:all")
	assert.Contains(t, body, `"code":"unsupported_topic"`)
}

// While connections are off, the connection attention topic is refused as a
// topic of an unknown type is.
func TestConnectionAttentionTopicNeedsConnections(t *testing.T) {
	t.Parallel()
	stream := func(connectionsOn bool, topic string) string {
		return firstTopicEvent(t, &Server{
			config:       &config.Config{ConnectionsEnabled: connectionsOn},
			apiV1:        namespacesAPI(t),
			eventService: eventstore.New(nil),
		}, topic)
	}

	assert.Contains(t, stream(false, "nosuchtopic:all"), `"code":"unsupported_topic"`)
	assert.Contains(t, stream(false, "connectionattention:all"), `"code":"unsupported_topic"`)
	body := stream(true, "connectionattention:all")
	assert.NotContains(t, body, "unsupported_topic")
	assert.Contains(t, body, topicEvent("connectionattention:all"))
}

// A change that the server's connection store reports wakes the attention
// topic once the SSE route is set up, so the topic reads the count again.
func TestConnectionChangeWakesAttentionTopic(t *testing.T) {
	t.Parallel()
	rootDir := t.TempDir()
	srv := &Server{
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir:         filepath.Join(rootDir, "dags"),
				SuspendFlagsDir: filepath.Join(rootDir, "flags"),
				DAGRunsDir:      filepath.Join(rootDir, "dag-runs"),
				QueueDir:        filepath.Join(rootDir, "queue"),
			},
			ConnectionsEnabled: true,
		},
		apiV1:         &apiv1.API{},
		eventService:  eventstore.New(nil),
		connectEvents: &ConnectEvents{},
	}
	srv.setupSSERoute(testContext(t), chi.NewMux(), "/api/v1")
	t.Cleanup(func() {
		if srv.appStream != nil {
			srv.appStream.Shutdown()
		}
		srv.sseMultiplexer.Shutdown()
	})
	srv.sseMultiplexer.SetMinInterval(sse.TopicTypeConnectionAttention, 0)
	var fetches atomic.Int64
	srv.sseMultiplexer.RegisterFetcher(sse.TopicTypeConnectionAttention, func(context.Context, string) (any, error) {
		return map[string]any{"fetches": fetches.Add(1)}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream?topic="+url.QueryEscape("connectionattention:all"), nil)
		sse.NewMultiplexHandler(srv.sseMultiplexer, nil, nil).HandleStream(httptest.NewRecorder(), req.WithContext(ctx))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	require.Eventually(t, func() bool { return fetches.Load() == 1 }, time.Second, 10*time.Millisecond)

	srv.connectEvents.Changed()
	require.Eventually(t, func() bool { return fetches.Load() == 2 }, 3*time.Second, 10*time.Millisecond)
}

// A reset of the stream of app events tells of files, not of runs: the change
// feed keeps its changes, so the lists do not read all their activity again.
func TestAppStreamResetKeepsRunChanges(t *testing.T) {
	t.Parallel()
	mux := sse.NewMultiplexer(sse.StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)
	srv := &Server{apiV1: &apiv1.API{}, sseMultiplexer: mux}
	changes := func() int {
		data, err := srv.apiV1.GetDAGRunChangesData(context.Background(), "all")
		require.NoError(t, err)
		return len(data.(openapiv1.DAGRunChanges).Changes)
	}
	srv.apiV1.DAGRunsChanged(nil)
	testutil.WaitForClockTick(t)
	srv.apiV1.DAGRunsChanged([]*eventstore.DAGRunStatusSnapshot{{Name: "d", DAGFile: "d"}})
	require.Equal(t, 1, changes())

	srv.wakeMultiplexedTopicsForAppEvent("", sse.AppEvent{Type: sse.AppEventTypeReset})
	assert.Equal(t, 1, changes())
}
