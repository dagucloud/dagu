// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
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

	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil, withDefaultProject(t))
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

// Backfill actions take project as every other action does, and refuse
// library, which their REST paths do not take.
func TestBackfillTakesProject(t *testing.T) {
	t.Parallel()

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill_cancel","name":"etl","backfillId":"b1","project":"infra"}`,
	))
	require.Nil(t, executeErr)
	require.Equal(t, "infra", input.Project)

	_, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill","name":"etl","from":"2026-01-01","project":"infra","library":true}`,
	))
	require.NotNil(t, executeErr)
	require.Equal(t, fieldLibrary, executeErr.Field)
}

// withDefaultProject returns an option that makes an API serve the default
// project of a registry of its own, as the API of every server does.
func withDefaultProject(t *testing.T) frontendapi.APIOption {
	t.Helper()
	registry := projectregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	return func(a *frontendapi.API) {
		serve := func(project.Project) (*frontendapi.API, bool) { return a, true }
		frontendapi.WithProjectAPIs(registry, serve, nil, nil)(a)
	}
}
