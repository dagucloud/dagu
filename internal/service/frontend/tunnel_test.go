// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/ipn"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	"github.com/dagucloud/dagu/v3/internal/test"
)

// unknownVisitor names a visitor whose address the tunnel cannot tell.
const unknownVisitor = "unknown"

// tunnel.allowed_ips admits a client of the tunnel by the address that
// Funnel tells, whatever headers it sends, refuses one whose address the
// tunnel cannot tell, and governs no request on TCP, which ip_access does.
// It replaces ip_access.allowed_ips for the tunnel.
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

// Without an allowlist, every client of the tunnel gets in, also one
// whose address the tunnel cannot tell.
func TestTunnel_NoAllowedIPs(t *testing.T) {
	t.Parallel()
	_, tunnelAddr := startTunnelServer(t, func(*config.Config) {})

	for _, from := range []string{"198.51.100.9:4567", unknownVisitor} {
		resp := visit(t, visitor(t, tunnelAddr, from), http.MethodGet, "http://"+tunnelAddr+"/api/v1/health", nil, "")
		assert.Equal(t, http.StatusOK, resp.StatusCode, from)
	}
}

// Without tunnel.allowed_ips, ip_access.allowed_ips governs the clients of
// the tunnel too, by the address that Funnel tells, so that no tunnel opens a
// server that the list restricts.
func TestTunnel_IPAccess(t *testing.T) {
	t.Parallel()
	_, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		cfg.Server.IPAccess.AllowedIPs = []string{"127.0.0.1", "203.0.113.0/24"}
		cfg.Server.IPAccess.TrustedProxies = []string{"127.0.0.1"}
	})

	for from, want := range map[string]int{
		"203.0.113.7:4567":  http.StatusOK,
		"198.51.100.9:4567": http.StatusForbidden,
		unknownVisitor:      http.StatusForbidden,
	} {
		resp := visit(t, visitor(t, tunnelAddr, from), http.MethodGet, "http://"+tunnelAddr+"/api/v1/health", http.Header{"X-Forwarded-For": {"203.0.113.7"}}, "")
		assert.Equal(t, want, resp.StatusCode, from)
	}
}

// tunnel.rate_limiting blocks a client of the tunnel by the address that
// Funnel tells: a header does not give it another bucket or the exemption of
// loopback, and another client signs in meanwhile.
func TestTunnel_RateLimiting(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		useBuiltinAuth(cfg)
		cfg.Tunnel.RateLimiting = config.TunnelRateLimitConfig{
			Enabled:              true,
			LoginAttempts:        2,
			WindowSeconds:        300,
			BlockDurationSeconds: 900,
		}
	})
	setupAdmin(t, server)
	attacker := visitor(t, tunnelAddr, "198.51.100.1:4567")
	other := visitor(t, tunnelAddr, "198.51.100.2:4567")
	login := "http://" + tunnelAddr + "/api/v1/auth/login"

	for range 2 {
		resp := visit(t, attacker, http.MethodPost, login, nil, wrongPassword)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	resp := visit(t, attacker, http.MethodPost, login, nil, rightPassword)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Equal(t, "900", resp.Header.Get("Retry-After"), "the block of tunnel.rate_limiting")

	for _, header := range []http.Header{
		{"True-Client-Ip": {"127.0.0.1"}},
		{"X-Forwarded-For": {"203.0.113.99"}},
		{"X-Real-Ip": {"203.0.113.98"}},
	} {
		resp := visit(t, attacker, http.MethodPost, login, header, rightPassword)
		assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "forged %v", header)
	}

	resp = visit(t, other, http.MethodPost, login, nil, rightPassword)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "another client of the tunnel signs in")
	resp = visit(t, http.DefaultClient, http.MethodPost, tcpURL(server)+"/api/v1/auth/login", nil, rightPassword)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "a client on TCP signs in")
}

// With tunnel.rate_limiting off, the server's own limit applies to each
// client of the tunnel apart, by the address that Funnel tells.
func TestTunnel_ServerLoginLimit(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, useBuiltinAuth)
	setupAdmin(t, server)
	attacker := visitor(t, tunnelAddr, "198.51.100.1:4567")
	other := visitor(t, tunnelAddr, "198.51.100.2:4567")
	login := "http://" + tunnelAddr + "/api/v1/auth/login"
	// The server's own limit: five failed sign-ins.
	const serverAttempts = 5

	for range serverAttempts {
		resp := visit(t, attacker, http.MethodPost, login, http.Header{"True-Client-Ip": {"127.0.0.1"}}, wrongPassword)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	resp := visit(t, attacker, http.MethodPost, login, nil, rightPassword)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	resp = visit(t, other, http.MethodPost, login, nil, rightPassword)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "another client of the tunnel signs in")
}

// A request through the tunnel comes from the address of its client that
// Funnel tells, not from the relay, whatever forwarding headers it sends:
// the audit log names that address for a failed sign-in.
func TestTunnel_ClientAddress(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		useBuiltinAuth(cfg)
		cfg.Server.Audit.Enabled = true
	}, frontend.WithLicenseManager(license.NewTestManager(license.FeatureAudit)))
	token := adminToken(t, server)
	// The audit log reads X-Forwarded-For, else X-Real-Ip.
	forged := http.Header{
		"X-Forwarded-For": {"203.0.113.99"},
		"X-Real-Ip":       {"203.0.113.98"},
	}

	resp := visit(t, visitor(t, tunnelAddr, "198.51.100.1:4567"), http.MethodPost, "http://"+tunnelAddr+"/api/v1/auth/login", forged, wrongPassword)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	var logs api.AuditLogsResponse
	server.Client().Get("/api/v1/audit?category=user&action=login_failed").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &logs)
	require.Len(t, logs.Entries, 1)
	require.NotNil(t, logs.Entries[0].IpAddress)
	assert.Equal(t, "198.51.100.1", *logs.Entries[0].IpAddress)
}

// Through the tunnel, the web terminal opens no shell on the host without
// tunnel.allow_terminal, under any request that opens it on TCP, and still
// opens a shell in a sandbox. The pages say so.
func TestTunnel_Terminal(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		useBuiltinAuth(cfg)
		cfg.Server.Terminal.Enabled = true
		cfg.Server.Terminal.MaxSessions = 5
	}, frontend.WithSandboxHost(noSandboxHost{}))
	token := adminToken(t, server)
	through := visitor(t, tunnelAddr, "203.0.113.7:4567")

	// Each opens the shell of the host on TCP. The last three are forms of
	// the first that a rule matching the path or the sandbox parameter could
	// miss.
	for _, tt := range []struct{ path, param string }{
		{path: "/api/v1/terminal/ws"},
		{path: "/api/v1/terminal/ws/"},
		{path: "/api/v1/terminal/ws", param: "Sandbox"},
		{path: "/api/v1/terminal/ws", param: "sandbox "},
	} {
		query := url.Values{"token": {token}}
		if tt.param != "" {
			query.Set(tt.param, "box")
		}
		status := dialTerminal(t, nil, tcpHost(server), tt.path, query)
		require.Equal(t, http.StatusSwitchingProtocols, status, "TCP did not open the shell of the host at %s with %q", tt.path, tt.param)
		status = dialTerminal(t, through, tunnelAddr, tt.path, query)
		assert.NotEqual(t, http.StatusSwitchingProtocols, status, "the tunnel opened the shell of the host at %s with %q", tt.path, tt.param)
	}

	sandbox := url.Values{"token": {token}, "sandbox": {"box"}}
	assert.Equal(t, http.StatusSwitchingProtocols, dialTerminal(t, through, tunnelAddr, "/api/v1/terminal/ws", sandbox), "the tunnel opens a shell in a sandbox")

	page := visit(t, through, http.MethodGet, "http://"+tunnelAddr+"/", nil, "")
	body := page.Body
	assert.Contains(t, body, `terminalEnabled: "false" === "true"`)
	assert.Contains(t, body, `tunnelBlocksTerminal: "true" === "true"`)
	page = visit(t, http.DefaultClient, http.MethodGet, tcpURL(server)+"/", nil, "")
	body = page.Body
	assert.Contains(t, body, `terminalEnabled: "true" === "true"`)
	assert.Contains(t, body, `tunnelBlocksTerminal: "false" === "true"`)
}

// tunnel.allow_terminal opens the shell of the host through the tunnel.
func TestTunnel_AllowTerminal(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(cfg *config.Config) {
		useBuiltinAuth(cfg)
		cfg.Server.Terminal.Enabled = true
		cfg.Server.Terminal.MaxSessions = 5
		cfg.Tunnel.AllowTerminal = true
	})
	token := adminToken(t, server)
	through := visitor(t, tunnelAddr, "203.0.113.7:4567")

	status := dialTerminal(t, through, tunnelAddr, "/api/v1/terminal/ws", url.Values{"token": {token}})
	assert.Equal(t, http.StatusSwitchingProtocols, status)
	page := visit(t, through, http.MethodGet, "http://"+tunnelAddr+"/", nil, "")
	assert.Contains(t, page.Body, `terminalEnabled: "true" === "true"`)
}

// Stopping the server stops serving the tunnel and closes its listener.
func TestTunnel_Shutdown(t *testing.T) {
	t.Parallel()
	server, tunnelAddr := startTunnelServer(t, func(*config.Config) {})

	server.Cancel()
	assert.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", tunnelAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	}, 10*time.Second, 20*time.Millisecond)
}

const (
	adminPassword = "adminpass"
	rightPassword = `{"username":"admin","password":"` + adminPassword + `"}`
	wrongPassword = `{"username":"admin","password":"wrong"}`
)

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

func useBuiltinAuth(cfg *config.Config) {
	cfg.Server.Auth.Mode = config.AuthModeBuiltin
	cfg.Server.Auth.Builtin.Token.Secret = "test-jwt-secret-key-tunnel"
	cfg.Server.Auth.Builtin.Token.TTL = time.Hour
}

// setupAdmin creates the admin of server on TCP.
func setupAdmin(t *testing.T, server test.Server) {
	t.Helper()
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: adminPassword,
	}).ExpectStatus(http.StatusOK).Send(t)
}

// adminToken creates the admin of server and returns its token.
func adminToken(t *testing.T, server test.Server) string {
	t.Helper()
	setupAdmin(t, server)
	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: adminPassword,
	}).ExpectStatus(http.StatusOK).Send(t)
	var result api.LoginResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.Token)
	return result.Token
}

func tcpHost(server test.Server) string {
	return net.JoinHostPort(server.Config.Server.Host, fmt.Sprint(server.Config.Server.Port))
}

func tcpURL(server test.Server) string {
	return "http://" + tcpHost(server)
}

// reply is what the tests read of a response, whose body is closed.
type reply struct {
	StatusCode int
	Header     http.Header
	Body       string
}

// visit sends a request with header and body, and returns the answer.
func visit(t *testing.T, client *http.Client, method, target string, header http.Header, body string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	require.NoError(t, err)
	maps.Copy(req.Header, header)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header, Body: string(data)}
}

// dialTerminal opens the web terminal at addr and path with query, through
// client or, when nil, directly, and returns the status of the handshake.
func dialTerminal(t *testing.T, client *http.Client, addr, path string, query url.Values) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws://"+addr+path+"?"+query.Encode(), &websocket.DialOptions{HTTPClient: client})
	if conn != nil {
		_ = conn.CloseNow()
		return resp.StatusCode
	}
	require.NotNil(t, resp, "%v", err)
	_ = resp.Body.Close()
	return resp.StatusCode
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

// noSandboxHost serves sandboxes but opens none: the terminal of a sandbox
// gets past its handshake and ends.
type noSandboxHost struct{}

func (noSandboxHost) OpenShell(context.Context, namespace.Namespace, string, string, io.Writer) (terminal.Sandbox, error) {
	return nil, errors.New("no sandbox opens in this test")
}
func (noSandboxHost) ID() (string, error)                          { return "host", nil }
func (noSandboxHost) List(context.Context) ([]storage.Info, error) { return nil, nil }
func (noSandboxHost) Stop(context.Context, storage.Namespace, string) (client.Ending, error) {
	return nil, storage.ErrNotFound
}
func (noSandboxHost) Delete(context.Context, storage.Namespace, string) (client.Ending, error) {
	return nil, storage.ErrNotFound
}
func (noSandboxHost) Check(context.Context) error     { return nil }
func (noSandboxHost) Unsupported() error              { return nil }
func (noSandboxHost) Limits() (storage.Limits, error) { return storage.Limits{}, nil }

func (noSandboxHost) Defaults() (storage.Defaults, error) { return storage.Defaults{}, nil }

func (noSandboxHost) OpenSignIn(context.Context, namespace.Namespace, string, io.Writer) (terminal.Sandbox, error) {
	return nil, errors.New("no sandbox opens in this test")
}

func (noSandboxHost) SignIns(context.Context, storage.Namespace) ([]storage.SignIn, error) {
	return nil, nil
}

func (noSandboxHost) SignOut(context.Context, storage.Namespace, string) error { return nil }

func (noSandboxHost) Settings(context.Context) (storage.SettingsReport, error) {
	return storage.SettingsReport{}, nil
}

func (noSandboxHost) SetSettings(context.Context, storage.HostSettings) (storage.SettingsReport, error) {
	return storage.SettingsReport{}, nil
}

func (noSandboxHost) ListCache(context.Context) ([]storage.CacheItem, error) { return nil, nil }

func (noSandboxHost) DeleteCache(context.Context, string) (storage.CacheItem, error) {
	return storage.CacheItem{}, storage.ErrNotFound
}

func (noSandboxHost) DeleteUnusedCache(context.Context) ([]storage.CacheItem, error) { return nil, nil }
