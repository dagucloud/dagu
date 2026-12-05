// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	baseURL, tcp, socket := startSocketTestServer(t, cfg)
	get := func(client *http.Client, base, path string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		require.NoError(t, err)
		req.Host = "rebind.example.com"
		req.Header.Set("Origin", "https://evil.example")
		return send(t, client, req)
	}

	status, _ := get(tcp, baseURL, "/api/v1/health")
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = get(socket, socketOrigin, "/api/v1/health")
	assert.Equal(t, http.StatusOK, status)
	status, peer := get(socket, socketOrigin, "/peer")
	assert.Equal(t, http.StatusOK, status)
	u, err := url.Parse(baseURL)
	require.NoError(t, err)
	assert.Equal(t, "localhost:"+u.Port()+" "+localSocketPeer, peer)
}

// With TLS on TCP, HTTPS keeps HTTP/2 whichever listener serves first, and a
// request on the socket gets no localhost origin, since no http:// origin
// reaches the TCP port.
func TestLocalSocketWithTLS(t *testing.T) {
	t.Parallel()

	cfg := newServeConfig()
	cfg.Server.TLS = writeTestCertificate(t)
	baseURL, _, socket := startSocketTestServer(t, cfg)
	https := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // self-signed test certificate
			ForceAttemptHTTP2: true,
		},
		Timeout: 5 * time.Second,
	}
	t.Cleanup(https.CloseIdleConnections)

	resp, err := https.Get(strings.Replace(baseURL, "http://", "https://", 1) + "/api/v1/health")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, 2, resp.ProtoMajor)
	req, err := http.NewRequest(http.MethodGet, socketOrigin+"/peer", nil)
	require.NoError(t, err)
	status, peer := send(t, socket, req)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, localSocketHost+" "+localSocketPeer, peer)
}

// A socket request is at localhost only where a browser on this host reaches
// the server's TCP listener over plain HTTP.
func TestLocalSocketHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ip   net.IP
		tls  bool
		want string
	}{
		{name: "Loopback", ip: net.IPv4(127, 0, 0, 1), want: "localhost:8080"},
		{name: "AllAddresses", ip: net.IPv6unspecified, want: "localhost:8080"},
		{name: "OtherAddress", ip: net.IPv4(192, 0, 2, 10), want: localSocketHost},
		{name: "OtherLoopback", ip: net.IPv4(127, 0, 0, 2), want: localSocketHost},
		{name: "TLS", ip: net.IPv4(127, 0, 0, 1), tls: true, want: localSocketHost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := newServeConfig()
			if tt.tls {
				cfg.Server.TLS = &config.TLSConfig{}
			}
			srv := &Server{config: cfg, listener: addrListener{addr: &net.TCPAddr{IP: tt.ip, Port: 8080}}}

			assert.Equal(t, tt.want, srv.localSocketHost())
		})
	}
}

// addrListener is a listener that only has an address.
type addrListener struct {
	net.Listener
	addr net.Addr
}

func (l addrListener) Addr() net.Addr { return l.addr }

// socketOrigin is the origin of the test requests on the local socket.
const socketOrigin = "http://dagu"

// startSocketTestServer serves cfg on TCP and on a local socket, with a
// route /peer that writes the host and the peer of a request, and returns
// the TCP base URL with a client for TCP and one for the socket.
func startSocketTestServer(t *testing.T, cfg *config.Config) (string, *http.Client, *http.Client) {
	t.Helper()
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
	return baseURL, tcp, socket
}

// send sends req with client and returns the status and body of the answer.
func send(t *testing.T, client *http.Client, req *http.Request) (int, string) {
	t.Helper()
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

// writeTestCertificate writes a self-signed certificate for 127.0.0.1 and
// returns the TLS settings that serve it.
func writeTestCertificate(t *testing.T) *config.TLSConfig {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	dir := t.TempDir()
	tlsCfg := &config.TLSConfig{CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
	require.NoError(t, os.WriteFile(tlsCfg.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(tlsCfg.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	return tlsCfg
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
