// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// The IP allowlist, host-name, and CORS checks guard TCP only. A request on
// the local socket passes each of them, and its handler sees it come from
// this host at the localhost origin of the server's TCP port.
func TestLocalSocketSkipsTCPChecks(t *testing.T) {
	t.Parallel()

	cfg := newServeConfig()
	cfg.Server.IPAccess = config.IPAccessConfig{AllowedIPs: []string{"192.0.2.10"}}
	cfg.Server.CORSAllowedOrigins = []string{"https://allowed.example"}
	path := filepath.Join(shortTempDir(t), "s.sock")
	baseURL, tcp := startServeTestServer(t, cfg, func(srv *Server) {
		WithLocalSocket(func(context.Context) (net.Listener, error) {
			return net.Listen("unix", path)
		})(srv)
		srv.RegisterRoutes(func(_ context.Context, router chi.Router, _ string) {
			router.Get("/peer", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, r.Host+" "+r.RemoteAddr)
			})
		})
	})
	socket := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
			DisableKeepAlives: true,
		},
		Timeout: 5 * time.Second,
	}
	get := func(client *http.Client, base, path string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		require.NoError(t, err)
		req.Host = "rebind.example.com"
		req.Header.Set("Origin", "https://evil.example")
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	status, _ := get(tcp, baseURL, "/api/v1/health")
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = get(socket, "http://dagu", "/api/v1/health")
	assert.Equal(t, http.StatusOK, status)
	status, peer := get(socket, "http://dagu", "/peer")
	assert.Equal(t, http.StatusOK, status)
	u, err := url.Parse(baseURL)
	require.NoError(t, err)
	assert.Equal(t, "localhost:"+u.Port()+" "+localSocketPeer, peer)
}

// onLocalSocket returns r as the server receives it on the local socket.
func onLocalSocket(r *http.Request) *http.Request {
	addr := &net.UnixAddr{Name: "dagu.sock", Net: "unix"}
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
}

// shortTempDir returns a new folder whose path leaves room for a socket
// name, which the temporary folder of macOS is too deep for.
func shortTempDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "dagu")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
