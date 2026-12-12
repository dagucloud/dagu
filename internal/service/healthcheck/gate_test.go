// Copyright (C) 2026 Yota Hamada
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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrationGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unavailable := errors.New("unavailable")
	gate, err := StartMigrationGate(ctx,
		[]GateEndpoint{
			{Addr: "127.0.0.1:0", HealthPath: "/api/v1/health"},
			// An endpoint may open its own listener, as the local socket does.
			{Listen: func() (net.Listener, error) { return net.Listen("unix", filepath.Join(t.TempDir(), "s.sock")) }, HealthPath: "/api/v1/health"},
			{Listen: func() (net.Listener, error) { return nil, unavailable }, Optional: true},
		},
		func() any { return map[string]any{"phase": "moving", "moved": 3} },
		WithInstance("instance-1", "profile-1"), WithAdmission())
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

	t.Run("StopFreesAddress", func(t *testing.T) {
		addr := gate.listeners[0].Addr().String()
		require.NoError(t, gate.Stop(ctx))
		stopped = true
		listener, err := net.Listen("tcp", addr)
		require.NoError(t, err)
		require.NoError(t, listener.Close())
	})
}
