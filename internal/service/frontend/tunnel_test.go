// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/ipn"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// unknownVisitor names a visitor whose address the tunnel cannot tell.
const unknownVisitor = "unknown"

// tunnel.allowed_ips admits a client of the tunnel by the address that
// Funnel tells, whatever headers it sends, refuses one whose address the
// tunnel cannot tell, and governs no request on TCP, which ip_access does.
func TestTunnel_AllowedIPs(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		cfg.Tunnel.AllowedIPs = []string{"203.0.113.0/24"}
		cfg.Server.IPAccess.AllowedIPs = []string{"127.0.0.1"}
	})
	health := "/api/v1/health"
	forged := http.Header{
		"X-Forwarded-For": {"203.0.113.7"},
		"X-Real-Ip":       {"203.0.113.7"},
		"True-Client-Ip":  {"203.0.113.7"},
	}

	tests := []struct {
		name    string
		visitor string
		header  http.Header
		want    int
	}{
		{name: "Inside", visitor: "203.0.113.7:4567", want: http.StatusOK},
		{name: "InsideWithForeignHeaders", visitor: "203.0.113.7:4567", header: http.Header{"X-Forwarded-For": {"198.51.100.9"}}, want: http.StatusOK},
		{name: "Outside", visitor: "198.51.100.9:4567", want: http.StatusForbidden},
		{name: "OutsideWithForgedHeaders", visitor: "198.51.100.9:4567", header: forged, want: http.StatusForbidden},
		{name: "OutsideAsLoopback", visitor: "198.51.100.9:4567", header: http.Header{"X-Forwarded-For": {"127.0.0.1"}}, want: http.StatusForbidden},
		{name: "UnknownAddress", visitor: unknownVisitor, header: forged, want: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := visit(t, visitor(t, tunnelAddr, tt.visitor), http.MethodGet, "http://"+tunnelAddr+health, tt.header, "")
			assert.Equal(t, tt.want, resp.StatusCode)
		})
	}

	// ip_access, which admits 127.0.0.1 alone, still admits the client on
	// TCP, whose address tunnel.allowed_ips does not list.
	resp := visit(t, http.DefaultClient, http.MethodGet, tcpURL(server)+health, nil, "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// Without tunnel.allowed_ips, every client of the tunnel gets in, also one
// whose address the tunnel cannot tell.
func TestTunnel_NoAllowedIPs(t *testing.T) {
	t.Parallel()
	_, tunnelAddr := startTunnelServer(t, func(*config.Config) {})

	for _, from := range []string{"198.51.100.9:4567", unknownVisitor} {
		resp := visit(t, visitor(t, tunnelAddr, from), http.MethodGet, "http://"+tunnelAddr+"/api/v1/health", nil, "")
		assert.Equal(t, http.StatusOK, resp.StatusCode, from)
	}
}

// startTunnelServer starts a server with the tunnel on and the
// configuration that mutate sets, whose tunnel serves a funnelListener, and
// returns it with the address of the tunnel.
func startTunnelServer(t *testing.T, mutate func(*config.Config), opts ...frontend.ServerOption) (test.Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Tunnel.Enabled = true
			mutate(cfg)
		}),
		test.WithServerOptions(append(opts, frontend.WithTunnelForTest(funnelListener{ln}))...),
	)
	return server, ln.Addr().String()
}

func tcpHost(server test.Server) string {
	return net.JoinHostPort(server.Config.Server.Host, fmt.Sprint(server.Config.Server.Port))
}

func tcpURL(server test.Server) string {
	return "http://" + tcpHost(server)
}

// visit sends a request with header and body, and returns the answer, whose
// body the test closes.
func visit(t *testing.T, client *http.Client, method, target string, header http.Header, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	require.NoError(t, err)
	for key, values := range header {
		req.Header[key] = values
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// visitor returns a client of the tunnel at addr from the visitor at from, an
// address, or unknownVisitor.
func visitor(t *testing.T, addr, from string) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if _, err := io.WriteString(conn, from+"\n"); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return conn, nil
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

// funnelListener hands out the connections of a listener as Funnel hands
// them to the tunnel: each one comes from the relay and names its visitor
// apart from the visitor's requests, here in a first line.
type funnelListener struct{ net.Listener }

func (l funnelListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, err := readLine(conn)
		if err != nil {
			_ = conn.Close()
			continue
		}
		if from == unknownVisitor {
			return addresslessConn{conn}, nil
		}
		src, err := netip.ParseAddrPort(from)
		if err != nil {
			_ = conn.Close()
			continue
		}
		return &ipn.FunnelConn{Conn: conn, Src: src}, nil
	}
}

// readLine reads the first line of conn without reading past it.
func readLine(conn net.Conn) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := conn.Read(b); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
}

// addresslessConn is a connection whose peer has no IP address.
type addresslessConn struct{ net.Conn }

func (addresslessConn) RemoteAddr() net.Addr { return &net.UnixAddr{Name: "relay", Net: "unix"} }
