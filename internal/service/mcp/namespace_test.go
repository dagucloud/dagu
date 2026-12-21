// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// A child run's log has a URI of its own, under its root run.
func TestChildRunLogsURI(t *testing.T) {
	t.Parallel()

	input, readErr := parseReadResourceURI("dagu://runs/etl/r1/sub/c1/logs?tail=5")
	require.Nil(t, readErr)
	require.Equal(t, readTargetRunLogs, input.Target)
	require.Equal(t, "c1", input.SubRunID)
	require.Equal(t, "tail=5", input.Query)

	input, readErr = parseReadToolInput(json.RawMessage(`{"target":"run_logs","name":"etl","dagRunId":"r1","subRunId":"c1"}`))
	require.Nil(t, readErr)
	require.Equal(t, "dagu://runs/etl/r1/sub/c1/logs", input.URI)

	// resources/read routes the URI, with or without tail, to the server's
	// handler, which answers here that no API is configured.
	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))
	for _, uri := range []string{"dagu://runs/etl/r1/sub/c1/logs", "dagu://runs/etl/r1/sub/c1/logs?tail=5"} {
		_, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
		require.ErrorContains(t, err, "dagu API is not configured", uri)
	}
}

// One watcher serves every session subscribed to a URI, so only a session
// that subscribed ends its own subscription.
func TestUnsubscribeKeepsOtherSessionsWatcher(t *testing.T) {
	t.Parallel()

	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil, withDefaultNamespace(t))
	svc := &Service{api: api, watchers: make(map[string]*resourceWatcher), watchPollInterval: time.Hour}
	const uri = "dagu://runs/etl/r1"
	subscriber, other := &mcpsdk.ServerSession{}, &mcpsdk.ServerSession{}
	ctx := context.Background()
	require.NoError(t, svc.subscribe(ctx, &mcpsdk.SubscribeRequest{Session: subscriber, Params: &mcpsdk.SubscribeParams{URI: uri}}))
	watching := func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		_, ok := svc.watchers[uri]
		return ok
	}

	require.NoError(t, svc.unsubscribe(ctx, &mcpsdk.UnsubscribeRequest{Session: other, Params: &mcpsdk.UnsubscribeParams{URI: uri}}))
	require.True(t, watching())
	require.NoError(t, svc.unsubscribe(ctx, &mcpsdk.UnsubscribeRequest{Session: subscriber, Params: &mcpsdk.UnsubscribeParams{URI: uri}}))
	require.False(t, watching())
}

// A session client (before revision 2026-07-28) that ends without
// unsubscribing leaves the watcher, and the watcher stops once no subscribed
// session is still connected. The SDK does not call the unsubscribe handler
// for a session that ends. Connected sessions, including a 2026-07-28 client
// listening for the URI, keep the watcher.
func TestRunWatcherDropsEndedSessions(t *testing.T) {
	t.Parallel()

	const uri = "dagu://runs/etl/r1"
	svc := &Service{
		// No run r1 is stored, so each poll fails; polling errors must not
		// end the watcher.
		api:               emptyRunsAPI(t),
		watchers:          make(map[string]*resourceWatcher),
		watchPollInterval: 10 * time.Millisecond,
		watchMaxErrors:    math.MaxInt,
	}
	svc.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: "dagu", Version: "v0.0.0"}, &mcpsdk.ServerOptions{
		Capabilities:       &mcpsdk.ServerCapabilities{Resources: &mcpsdk.ResourceCapabilities{Subscribe: true}},
		SubscribeHandler:   svc.subscribe,
		UnsubscribeHandler: svc.unsubscribe,
	})
	ctx := context.Background()
	connect := func(version string) *mcpsdk.ClientSession {
		serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
		serverSession, err := svc.server.Connect(ctx, serverTransport, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = serverSession.Close() })
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "dagu-mcp-test", Version: "v0.0.0"}, nil)
		session, err := client.Connect(ctx, clientTransport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	ending, staying, listening := connect(sessionRevision), connect(sessionRevision), connect("")
	for _, session := range []*mcpsdk.ClientSession{ending, staying, listening} {
		require.NoError(t, session.Subscribe(ctx, &mcpsdk.SubscribeParams{URI: uri}))
	}
	subscribers := func() (int, bool) {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		watcher, ok := svc.watchers[uri]
		if !ok {
			return 0, false
		}
		return len(watcher.sessions), true
	}
	hasSubscribers := func(want int) func() bool {
		return func() bool {
			count, watching := subscribers()
			return watching && count == want
		}
	}
	// The listening client subscribes from a stream it opens in the
	// background.
	require.Eventually(t, hasSubscribers(3), testConnectTimeout, 10*time.Millisecond)

	require.NoError(t, ending.Close())
	require.Eventually(t, hasSubscribers(2), testConnectTimeout, 10*time.Millisecond)
	// Many polls later, the connected sessions are all still there.
	time.Sleep(100 * time.Millisecond)
	require.True(t, hasSubscribers(2)())

	require.NoError(t, staying.Close())
	require.Eventually(t, hasSubscribers(1), testConnectTimeout, 10*time.Millisecond)
	require.NoError(t, listening.Close())
	require.Eventually(t, func() bool {
		_, watching := subscribers()
		return !watching
	}, testConnectTimeout, 10*time.Millisecond)
}

// Backfill actions take namespace as every other action does, and refuse
// library, which their REST paths do not take.
func TestBackfillTakesNamespace(t *testing.T) {
	t.Parallel()

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill_cancel","name":"etl","backfillId":"b1","namespace":"infra"}`,
	))
	require.Nil(t, executeErr)
	require.Equal(t, "infra", input.Namespace)

	_, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill","name":"etl","from":"2026-01-01","namespace":"infra","library":true}`,
	))
	require.NotNil(t, executeErr)
	require.Equal(t, fieldLibrary, executeErr.Field)
}

// withDefaultNamespace returns an option that makes an API serve the default
// namespace of a registry of its own, as the API of every server does.
// emptyRunsAPI returns an API of the default namespace whose run store holds
// no run, so each read of a run fails.
func emptyRunsAPI(t *testing.T) *frontendapi.API {
	t.Helper()
	cfg := &config.Config{}
	cfg.Paths.DataDir = t.TempDir()
	cfg.Paths.DAGRunsDir = filepath.Join(cfg.Paths.DataDir, "dag-runs")
	return frontendapi.New(nil, persisfile.NewDAGRunRepository(cfg), nil, nil, runtime.Manager{}, cfg, nil, nil,
		prometheus.NewRegistry(), nil, withDefaultNamespace(t))
}

func withDefaultNamespace(t *testing.T) frontendapi.APIOption {
	t.Helper()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	return func(a *frontendapi.API) {
		serve := func(namespace.Namespace) (*frontendapi.API, bool) { return a, true }
		frontendapi.WithNamespaceAPIs(registry, serve, nil, nil)(a)
	}
}
