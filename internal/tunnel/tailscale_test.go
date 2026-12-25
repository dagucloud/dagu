// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package tunnel_test

import (
	"crypto/tls"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/ipn"

	"github.com/dagucloud/dagu/v2/internal/tunnel"
)

// A connection that Funnel relays has the address of its visitor, not the
// relay's, also under TLS; one from the tailnet has its peer's; and one whose
// peer has no IP address has none.
func TestClientAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	peer, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = peer.Close() })
	conn, err := ln.Accept()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	pipe, _ := net.Pipe()
	t.Cleanup(func() { _ = pipe.Close() })

	visitor := netip.MustParseAddrPort("203.0.113.7:4567")
	funnel := &ipn.FunnelConn{Conn: conn, Src: visitor}
	peerAddr := netip.MustParseAddrPort(peer.LocalAddr().String())

	tests := []struct {
		name string
		conn net.Conn
		want netip.AddrPort
	}{
		{name: "Funnel", conn: funnel, want: visitor},
		{name: "FunnelOverTLS", conn: tls.Server(funnel, &tls.Config{}), want: visitor},
		{name: "FunnelMappedSource", conn: &ipn.FunnelConn{Conn: conn, Src: netip.MustParseAddrPort("[::ffff:203.0.113.7]:4567")}, want: visitor},
		{name: "Tailnet", conn: conn, want: peerAddr},
		{name: "TailnetOverTLS", conn: tls.Server(conn, &tls.Config{}), want: peerAddr},
		{name: "NoAddress", conn: pipe},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tunnel.ClientAddr(tt.conn))
		})
	}
}

// A node that cannot start, here on a state folder that became a file, fails
// Start with the error of tsnet, and the tunnel reports it.
func TestTailscaleProviderStartFailure(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "tailscale")
	p, err := tunnel.NewTailscaleProvider(&tunnel.TailscaleConfig{Hostname: "dagu-test", StateDir: stateDir}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Remove(stateDir))
	require.NoError(t, os.WriteFile(stateDir, nil, 0o600))

	err = p.Start(t.Context())
	require.ErrorContains(t, err, "failed to start tailscale")
	assert.Equal(t, tunnel.StatusError, p.Info().Status)
}
