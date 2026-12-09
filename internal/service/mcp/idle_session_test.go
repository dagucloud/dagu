// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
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
		// No run is stored, so each poll fails; polling errors must not end
		// the watcher.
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
