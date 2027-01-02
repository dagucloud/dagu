// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package healthcheck

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrationGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unavailable := errors.New("unavailable")
	var stops atomic.Int32
	gate, err := StartMigrationGate(ctx,
		[]GateEndpoint{
			{Addr: "127.0.0.1:0", HealthPath: "/api/v1/health"},
			// An endpoint may open its own listener, as the local socket does.
			{Listen: func() (net.Listener, error) { return net.Listen("unix", filepath.Join(t.TempDir(), "s.sock")) }, HealthPath: "/api/v1/health"},
			{Listen: func() (net.Listener, error) { return nil, unavailable }, Optional: true},
		},
		func() any { return map[string]any{"phase": "moving", "moved": 3} },
		WithInstance("instance-1", "profile-1"), WithAdmission(),
		WithStopRuns("/api/v1/desktop/migration/stop-runs", func() { stops.Add(1) }))
	require.NoError(t, err)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = gate.Stop(ctx)
		}
	})
	base := "http://" + gate.listeners[0].Addr().String()

	t.Run("OptionalEndpointFails", func(t *testing.T) {
		addr, err := gate.Listening(2)
		assert.Nil(t, addr)
		assert.ErrorIs(t, err, unavailable)
	})

	// Health tells the progress on every endpoint, and the process and its
	// admission only on the Unix socket, since TCP may face a network.
	t.Run("HealthReportsProgress", func(t *testing.T) {
		progress := map[string]any{"phase": "moving", "moved": float64(3)}
		for i, want := range []map[string]any{
			{"status": "migrating", "migration": progress},
			{
				"status": "migrating", "migration": progress,
				"instanceId": "instance-1", "profileId": "profile-1",
				"admission": "closed", "admissionReason": gateRefusal,
			},
		} {
			addr, err := gate.Listening(i)
			require.NoError(t, err)
			client := &http.Client{Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, addr.Network(), addr.String())
				},
			}}
			resp, err := client.Get("http://gate/api/v1/health")
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			var body map[string]any
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
			_ = resp.Body.Close()
			assert.Equal(t, want, body, addr.Network())
		}
	})

	t.Run("OtherRequestsUnavailable", func(t *testing.T) {
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/dags"},
			{http.MethodGet, "/"},
			{http.MethodPost, "/api/v1/health"},
		} {
			request, err := http.NewRequestWithContext(ctx, req.method, base+req.path, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s %s", req.method, req.path)
			assert.Equal(t, gateRetryAfter, resp.Header.Get("Retry-After"))
		}
	})

	// The route of WithStopRuns exists on the Unix socket alone, for POST.
	t.Run("StopRunsOnSocketOnly", func(t *testing.T) {
		socket, err := gate.Listening(1)
		require.NoError(t, err)
		client := &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, socket.Network(), socket.String())
			},
		}}
		do := func(client *http.Client, method, url string) (status int, allow string) {
			request, err := http.NewRequestWithContext(ctx, method, url, nil)
			require.NoError(t, err)
			resp, err := client.Do(request)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			return resp.StatusCode, resp.Header.Get("Allow")
		}
		const route = "/api/v1/desktop/migration/stop-runs"

		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
			status, allow := do(client, method, "http://gate"+route)
			assert.Equal(t, http.StatusMethodNotAllowed, status, method)
			assert.Equal(t, http.MethodPost, allow, method)
		}
		status, _ := do(http.DefaultClient, http.MethodPost, base+route)
		assert.Equal(t, http.StatusServiceUnavailable, status, "TCP")
		assert.Zero(t, stops.Load())

		status, _ = do(client, http.MethodPost, "http://gate"+route)
		assert.Equal(t, http.StatusNoContent, status)
		assert.Equal(t, int32(1), stops.Load())
	})

	// A connection that never sends a request, as a browser opens in advance,
	// does not keep the gate from stopping.
	t.Run("StopFreesAddress", func(t *testing.T) {
		addr := gate.listeners[0].Addr().String()
		unused, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		defer func() { _ = unused.Close() }()
		require.NoError(t, gate.Stop(ctx))
		stopped = true
		listener, err := net.Listen("tcp", addr)
		require.NoError(t, err)
		require.NoError(t, listener.Close())
	})
}

// A browser that asks for a page gets one that reads the health path of its
// endpoint, with the status of a refused request. curl, fetch, and API
// clients keep the text.
func TestMigrationPage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gate, err := StartMigrationGate(ctx,
		[]GateEndpoint{{Addr: "127.0.0.1:0", HealthPath: "/dagu/api/v1/health"}},
		func() any { return map[string]any{"phase": "moving"} })
	require.NoError(t, err)
	t.Cleanup(func() { _ = gate.Stop(ctx) })
	addr, err := gate.Listening(0)
	require.NoError(t, err)
	url := "http://" + addr.String() + "/dagu/namespaces/ops/dags?tab=runs"
	browser := "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8"

	for _, tc := range []struct {
		method, accept string
		page           bool
	}{
		{http.MethodGet, browser, true},
		{http.MethodHead, browser, true},
		{http.MethodGet, "text/plain;q=0.5, text/html", true},
		{http.MethodGet, "*/*", false},
		{http.MethodGet, "", false},
		{http.MethodGet, "application/json", false},
		{http.MethodGet, "text/*", false},
		{http.MethodGet, "text/html, text/plain", false},
		{http.MethodGet, "text/html;q=0, */*", false},
		// The page would post the form again when it reloads.
		{http.MethodPost, browser, false},
	} {
		req, err := http.NewRequestWithContext(ctx, tc.method, url, nil)
		require.NoError(t, err)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		_ = resp.Body.Close()
		name := tc.method + " " + tc.accept
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, name)
		assert.Equal(t, gateRetryAfter, resp.Header.Get("Retry-After"), name)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), name)
		assert.Equal(t, "Accept", resp.Header.Get("Vary"), name)
		if !tc.page {
			assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"), name)
			assert.Equal(t, gateRefusal+"\n", string(body), name)
			continue
		}
		assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"), name)
		assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "script-src 'sha256-", name)
		assert.Equal(t, strconv.Itoa(len(migrationPage("/dagu/api/v1/health"))), resp.Header.Get("Content-Length"), name)
		if tc.method == http.MethodGet {
			assert.Contains(t, string(body), `data-health="/dagu/api/v1/health"`)
		} else {
			assert.Empty(t, body)
		}
	}
}
