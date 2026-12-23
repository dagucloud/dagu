// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func destinations(t *testing.T, defaultPort int, texts ...string) []sandbox.Destination {
	t.Helper()
	list := make([]sandbox.Destination, 0, len(texts))
	for _, text := range texts {
		destination, err := sandbox.ParseDestination(text, defaultPort)
		require.NoError(t, err, text)
		list = append(list, destination)
	}
	return list
}

func TestParseDestinationRejects(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"", ":443", "api.example.com:", "api.example.com:0", "api.example.com:65536", "api.example.com:0443",
		"api.example.com:https", "https://api.example.com", "api.example.com/path", "api example.com", "*.",
		"*.*.example.com", "a..b", "*.10.0.0.1", "user@example.com", "api.example.com\n", "api.\x00example.com",
		"[::1", "[::1]:", "[10.0.0.1]:443", "2001:db8::zz", "bü_cher.example", "api.example.com..",
	} {
		_, err := sandbox.ParseDestination(text, sandbox.DefaultPort)
		assert.Error(t, err, "%q", text)
	}
}

func TestDestinationMatches(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		entry, host string
		port        int
		want        bool
	}{
		{"api.example.com", "API.example.com.", 443, true},
		{"api.example.com", "api.example.com", 80, false},
		{"api.example.com:80", "api.example.com", 80, true},
		{"api.example.com", "evil-api.example.com", 443, false},
		{"api.example.com", "api.example.com.evil.test", 443, false},
		{"*.example.net", "a.b.example.net", 443, true},
		{"*.example.net", "example.net", 443, false},
		{"*.example.net", "xexample.net", 443, false},
		{"*.example.net", ".example.net", 443, false},
		{"[2001:DB8::1]:8443", "2001:0db8:0:0:0:0:0:1", 8443, true},
		{"2001:db8::1", "2001:db8::1", 443, true},
		{"Bücher.example", "xn--bcher-kva.example", 443, true},
		{"xn--bcher-kva.example", "BÜCHER.example。", 443, true},
		// IDNA does not map U+0130 to "i", as Go does.
		{"bi.example", "bİ.example", 443, false},
	} {
		assert.Equal(t, tc.want, destinations(t, sandbox.DefaultPort, tc.entry)[0].Matches(tc.host, tc.port), "%s %s:%d", tc.entry, tc.host, tc.port)
	}
	assert.True(t, destinations(t, 0, "api.example.com")[0].Matches("api.example.com", 80), "without a default port, every port matches")
}

func TestNetwork(t *testing.T) {
	t.Parallel()

	hostAddrs := []netip.Addr{netip.MustParseAddr("203.0.114.7"), netip.MustParseAddr("192.168.1.5")}
	open := sandbox.Network{Open: true}
	listed := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort,
		"db.internal", "*.example.com", "10.1.2.3", "localhost", "169.254.169.254", "168.63.129.16", "64:ff9b::7f00:1")}
	denying := sandbox.Network{Open: true, Deny: destinations(t, 0, "bad.example.com", "8.8.8.8")}

	for _, tc := range []struct {
		name    string
		network sandbox.Network
		host    string
		addr    string
		want    error
	}{
		{"public", open, "example.com", "1.1.1.1", nil},
		{"private", open, "example.com", "10.0.0.1", sandbox.ErrPrivateRange},
		{"private in NAT64", open, "example.com", "64:ff9b::a00:1", sandbox.ErrPrivateRange},
		{"shared range", open, "example.com", "100.64.0.1", sandbox.ErrPrivateRange},
		{"loopback", open, "example.com", "127.0.0.1", sandbox.ErrHostAddress},
		{"mapped loopback", open, "example.com", "::ffff:127.0.0.1", sandbox.ErrHostAddress},
		{"address of the host", open, "example.com", "203.0.114.7", sandbox.ErrHostAddress},
		{"metadata", open, "example.com", "169.254.169.254", sandbox.ErrHostAddress},
		{"zone", open, "example.com", "fe80::1%en0", sandbox.ErrHostAddress},
		{"not listed", listed, "other.test", "1.1.1.1", sandbox.ErrNotListed},
		{"exact name to a private address", listed, "db.internal", "10.0.0.9", nil},
		{"exact private address", listed, "10.1.2.3", "10.1.2.3", nil},
		{"wildcard to a private address", listed, "a.example.com", "10.0.0.9", sandbox.ErrPrivateRange},
		{"wildcard to a public address", listed, "a.example.com", "1.1.1.1", nil},
		{"exact name to the host", listed, "db.internal", "192.168.1.5", sandbox.ErrHostAddress},
		{"listed loopback", listed, "localhost", "127.0.0.1", sandbox.ErrHostAddress},
		{"listed metadata", listed, "169.254.169.254", "169.254.169.254", sandbox.ErrHostAddress},
		{"listed metadata in a public range", listed, "168.63.129.16", "168.63.129.16", sandbox.ErrHostAddress},
		{"listed loopback in NAT64", listed, "64:ff9b::7f00:1", "64:ff9b::7f00:1", sandbox.ErrHostAddress},
		{"denied name", denying, "bad.example.com", "1.1.1.1", sandbox.ErrDenied},
		{"denied address", denying, "good.example.com", "8.8.8.8", sandbox.ErrDenied},
		{"empty list", sandbox.Network{}, "example.com", "1.1.1.1", sandbox.ErrNotListed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.network.CheckAddr(tc.host, 443, netip.MustParseAddr(tc.addr), hostAddrs)
			require.ErrorIs(t, err, tc.want)
			if tc.want == nil {
				require.NoError(t, err)
			}
		})
	}
}
