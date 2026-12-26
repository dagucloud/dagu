// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
)

func TestIPAccessPolicyDirectPeer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		allowedIPs []string
		remoteAddr string
		wantStatus int
	}{
		{name: "Disabled", remoteAddr: "invalid", wantStatus: http.StatusNoContent},
		{name: "ExactIPv4", allowedIPs: []string{"203.0.113.10"}, remoteAddr: "203.0.113.10:1234", wantStatus: http.StatusNoContent},
		{name: "IPv4CIDR", allowedIPs: []string{"203.0.113.0/24"}, remoteAddr: "203.0.113.10:1234", wantStatus: http.StatusNoContent},
		{name: "IPv6CIDR", allowedIPs: []string{"2001:db8::/32"}, remoteAddr: "[2001:db8::10]:1234", wantStatus: http.StatusNoContent},
		{name: "IPv4MappedIPv6", allowedIPs: []string{"203.0.113.10"}, remoteAddr: "[::ffff:203.0.113.10]:1234", wantStatus: http.StatusNoContent},
		{name: "Denied", allowedIPs: []string{"203.0.113.10"}, remoteAddr: "198.51.100.7:1234", wantStatus: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy, err := newIPAccessPolicy(config.IPAccessConfig{AllowedIPs: tt.allowedIPs}, nil)
			require.NoError(t, err)

			called := false
			handler := policy.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			recorder := httptest.NewRecorder()

			handler.ServeHTTP(recorder, req)

			assert.Equal(t, tt.wantStatus, recorder.Code)
			assert.Equal(t, tt.wantStatus == http.StatusNoContent, called)
			if tt.wantStatus == http.StatusForbidden {
				assert.Equal(t, "access denied\n", recorder.Body.String())
			}
		})
	}
}

func TestIPAccessPolicyTrustedProxy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		remoteAddr string
		headers    http.Header
		wantStatus int
	}{
		{
			name:       "ForwardedClient",
			remoteAddr: "10.0.0.2:1234",
			headers:    http.Header{"X-Forwarded-For": []string{"198.51.100.25, 10.0.0.1"}},
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "ForwardedClientWithPort",
			remoteAddr: "10.0.0.2:1234",
			headers:    http.Header{"X-Forwarded-For": []string{"198.51.100.25:4567"}},
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "RealIPFallback",
			remoteAddr: "10.0.0.2:1234",
			headers:    http.Header{"X-Real-Ip": []string{"198.51.100.25"}},
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "SpoofedLeftmostForwardedAddress",
			remoteAddr: "10.0.0.2:1234",
			headers:    http.Header{"X-Forwarded-For": []string{"198.51.100.25, 203.0.113.7, 10.0.0.1"}},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "MalformedForwardedAddress",
			remoteAddr: "10.0.0.2:1234",
			headers:    http.Header{"X-Forwarded-For": []string{"198.51.100.25, invalid"}},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "TrustedPeerWithoutHeaders",
			remoteAddr: "10.0.0.2:1234",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy, err := newIPAccessPolicy(config.IPAccessConfig{
				AllowedIPs:     []string{"198.51.100.25"},
				TrustedProxies: []string{"10.0.0.0/8"},
			}, nil)
			require.NoError(t, err)

			handler := policy.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			req.Header = tt.headers
			recorder := httptest.NewRecorder()

			handler.ServeHTTP(recorder, req)

			assert.Equal(t, tt.wantStatus, recorder.Code)
		})
	}
}

// Without trusted_proxies, the allowlist judges a proxy on the same host by
// its own address: allowed_ips can admit that proxy alone, and a header that
// a client sent through it does not pass the list.
func TestIPAccessPolicyLoopbackProxy(t *testing.T) {
	t.Parallel()

	for allowed, want := range map[string]int{
		"127.0.0.1":     http.StatusNoContent,
		"198.51.100.25": http.StatusForbidden,
	} {
		policy, err := newIPAccessPolicy(config.IPAccessConfig{AllowedIPs: []string{allowed}}, nil)
		require.NoError(t, err)
		handler := policy.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", "198.51.100.25")
		recorder := httptest.NewRecorder()

		handler.ServeHTTP(recorder, req)

		assert.Equal(t, want, recorder.Code, "allowed_ips %s", allowed)
	}
}

// A peer that trusted_proxies does not list cannot name the client to the
// allowlist, even at a loopback address.
func TestIPAccessPolicyIgnoresForwardedHeadersFromUntrustedPeer(t *testing.T) {
	t.Parallel()

	policy, err := newIPAccessPolicy(config.IPAccessConfig{
		AllowedIPs:     []string{"198.51.100.25"},
		TrustedProxies: []string{"10.0.0.0/8"},
	}, nil)
	require.NoError(t, err)
	handler := policy.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, peer := range []string{"203.0.113.7:1234", "127.0.0.1:1234"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-For", "198.51.100.25")
		recorder := httptest.NewRecorder()

		handler.ServeHTTP(recorder, req)

		assert.Equal(t, http.StatusForbidden, recorder.Code, "peer %s", peer)
	}
}

// The client that the limit on failed sign-ins and the audit log see is the
// peer, or, behind a proxy, the rightmost address of X-Forwarded-For that is
// not a proxy, else X-Real-IP. A proxy is one of trusted_proxies or a
// loopback address, listed or not. What a client writes ahead of the address
// that a proxy appends, and every other forwarding header, does not count.
func TestIPAccessPolicyIdentifyClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		trustedProxies []string
		remoteAddr     string
		header         http.Header
		localSocket    bool
		want           string // empty when the client cannot be told
	}{
		{name: "DirectPeer", remoteAddr: "10.0.0.5:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7"}, "X-Real-Ip": {"203.0.113.7"}}, want: "10.0.0.5"},
		{name: "LoopbackPeer", remoteAddr: "127.0.0.1:1234", want: "127.0.0.1"},
		{name: "LoopbackProxy", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "IPv6LoopbackProxy", remoteAddr: "[::1]:1234", header: http.Header{"X-Forwarded-For": {"2001:db8::7"}}, want: "2001:db8::7"},
		{name: "ForgedTrueClientIP", remoteAddr: "127.0.0.1:1234", header: http.Header{"True-Client-Ip": {"127.0.0.1"}, "X-Forwarded-For": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "ForgedRealIP", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Real-Ip": {"127.0.0.1"}, "X-Forwarded-For": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "ForgedLeftmost", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"127.0.0.1, 203.0.113.7"}}, want: "203.0.113.7"},
		{name: "ForgedHeaderLine", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"127.0.0.1", "203.0.113.7"}}, want: "203.0.113.7"},
		{name: "MalformedLeftmost", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"invalid, 203.0.113.7"}}, want: "203.0.113.7"},
		{name: "Malformed", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7, invalid"}}},
		{name: "EmptyElements", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7, ", ""}}, want: "203.0.113.7"},
		{name: "ProxyChain", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7, 127.0.0.1"}}, want: "203.0.113.7"},
		{name: "LocalClientThroughProxy", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"127.0.0.1"}}, want: "127.0.0.1"},
		{name: "RealIPWithoutForwardedFor", remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Real-Ip": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "TrueClientIPAlone", remoteAddr: "127.0.0.1:1234", header: http.Header{"True-Client-Ip": {"203.0.113.7"}}, want: "127.0.0.1"},
		{name: "ListedProxy", trustedProxies: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.2:1234", header: http.Header{"X-Forwarded-For": {"127.0.0.1, 203.0.113.7, 10.0.0.1"}}, want: "203.0.113.7"},
		{name: "UnlistedLoopback", trustedProxies: []string{"10.0.0.0/8"}, remoteAddr: "127.0.0.1:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "UnlistedIPv6Loopback", trustedProxies: []string{"127.0.0.1"}, remoteAddr: "[::1]:1234", header: http.Header{"X-Forwarded-For": {"203.0.113.7"}}, want: "203.0.113.7"},
		{name: "LocalSocket", remoteAddr: localSocketPeer, header: http.Header{"X-Forwarded-For": {"203.0.113.7"}}, localSocket: true, want: "127.0.0.1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy, err := newIPAccessPolicy(config.IPAccessConfig{TrustedProxies: tt.trustedProxies}, nil)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			req.RemoteAddr = tt.remoteAddr
			req.Header = tt.header
			if tt.localSocket {
				req = onLocalSocket(req)
			}

			var client string
			var ok bool
			policy.identifyClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				client, ok = authmodel.ClientIPFromContext(r.Context())
			})).ServeHTTP(httptest.NewRecorder(), req)

			if tt.want == "" {
				assert.False(t, ok, "client %s", client)
				return
			}
			require.True(t, ok)
			assert.Equal(t, tt.want, client)
		})
	}
}

func TestNewIPAccessPolicyRejectsInvalidNetworks(t *testing.T) {
	t.Parallel()

	_, err := newIPAccessPolicy(config.IPAccessConfig{AllowedIPs: []string{"invalid"}}, nil)

	require.ErrorContains(t, err, `allowed IP "invalid"`)
}

// Identity headers count only when the direct peer is a trusted proxy, or a
// loopback peer when no trusted proxies are configured. Forwarded headers do
// not change the peer. A request on the local socket, whose peer reads as
// loopback, never counts, nor does one through the tunnel, whatever its
// client's address.
func TestIPAccessPolicyFromTrustedProxy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		trustedProxies []string
		remoteAddr     string
		localSocket    bool
		throughTunnel  bool
		want           bool
	}{
		{name: "DefaultLoopbackIPv4", remoteAddr: "127.0.0.1:1234", want: true},
		{name: "DefaultLoopbackIPv6", remoteAddr: "[::1]:1234", want: true},
		{name: "DefaultRemote", remoteAddr: "203.0.113.10:1234"},
		{name: "ListedProxy", trustedProxies: []string{"10.42.0.0/16"}, remoteAddr: "10.42.1.5:1234", want: true},
		{name: "UnlistedLoopback", trustedProxies: []string{"10.42.0.0/16"}, remoteAddr: "127.0.0.1:1234"},
		{name: "UnlistedRemote", trustedProxies: []string{"10.42.0.0/16"}, remoteAddr: "203.0.113.10:1234"},
		{name: "InvalidPeer", remoteAddr: "invalid"},
		{name: "LocalSocket", remoteAddr: localSocketPeer, localSocket: true},
		{name: "TunnelListed", trustedProxies: []string{"203.0.113.0/24"}, remoteAddr: "203.0.113.7:4567", throughTunnel: true},
		{name: "TunnelLoopback", remoteAddr: "127.0.0.1:1234", throughTunnel: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy, err := newIPAccessPolicy(config.IPAccessConfig{TrustedProxies: tt.trustedProxies}, nil)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/proxy-login", nil)
			req.RemoteAddr = tt.remoteAddr
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
			if tt.localSocket {
				req = onLocalSocket(req)
			}
			if tt.throughTunnel {
				req = req.WithContext(auth.WithTunnelClient(req.Context(), netip.MustParseAddrPort(tt.remoteAddr)))
			}

			assert.Equal(t, tt.want, policy.fromTrustedProxy(req))
		})
	}
}
