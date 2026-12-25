// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"net/netip"
	"testing"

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

func TestNetworkCheckHost(t *testing.T) {
	t.Parallel()

	listed := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort, "api.example.com", "*.example.net", "10.1.2.3:5432")}
	denying := sandbox.Network{Open: true, Deny: destinations(t, 0, "*.internal", "8.8.8.8")}
	everyPublic := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort, "*", "host.internal:5432")}
	widest := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort, "*", "*.internal")}
	denyingPublic := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort, "*", "*.example.net", "db.example.com", "host.internal:5432"),
		Deny: destinations(t, 0, "*")}
	denyingLoopback := func(entry string) sandbox.Network {
		return sandbox.Network{Allow: everyPublic.Allow, Deny: destinations(t, 0, entry)}
	}

	for _, tc := range []struct {
		name    string
		network sandbox.Network
		host    string
		port    int
		want    error
	}{
		{"open", sandbox.Network{Open: true}, "example.com", 22, nil},
		{"listed", listed, "api.example.com", 443, nil},
		{"listed on another port", listed, "api.example.com", 80, sandbox.ErrNotListed},
		{"below a wildcard", listed, "a.example.net", 443, nil},
		{"listed address", listed, "10.1.2.3", 5432, nil},
		{"not listed", listed, "example.org", 443, sandbox.ErrNotListed},
		{"empty list", sandbox.Network{}, "example.com", 443, sandbox.ErrNotListed},
		{"denied name on every port", denying, "db.internal", 5432, sandbox.ErrDenied},
		{"denied address", denying, "8.8.8.8", 53, sandbox.ErrDenied},
		{"denied although listed", sandbox.Network{Allow: listed.Allow, Deny: destinations(t, 0, "api.example.com")}, "api.example.com", 443, sandbox.ErrDenied},
		{"every public address", everyPublic, "example.com", 22, nil},
		{"every public address by address", everyPublic, "1.1.1.1", 53, nil},
		{"host.internal on a listed port", everyPublic, "host.internal", 5432, nil},
		{"host.internal on another port", everyPublic, "host.internal", 6379, sandbox.ErrThisHost},
		{"host.internal by wildcards", widest, "host.internal", 443, sandbox.ErrThisHost},
		{"host.internal without network", sandbox.Network{Open: true}, "host.internal", 5432, sandbox.ErrThisHost},
		{"host.internal denied", sandbox.Network{Allow: everyPublic.Allow, Deny: destinations(t, 0, "host.internal")}, "host.internal", 5432, sandbox.ErrDenied},
		{"host.internal denied by a wildcard", sandbox.Network{Allow: everyPublic.Allow, Deny: destinations(t, 0, "*.internal")}, "host.internal", 5432, sandbox.ErrDenied},
		// host.internal leads to both loopback addresses, so that denying
		// either one on the port denies it.
		{"host.internal with 127.0.0.1 denied", denyingLoopback("127.0.0.1:5432"), "host.internal", 5432, sandbox.ErrDenied},
		{"host.internal with ::1 denied", denyingLoopback("::1"), "host.internal", 5432, sandbox.ErrDenied},
		{"host.internal with another loopback port denied", denyingLoopback("127.0.0.1:6379"), "host.internal", 5432, nil},
		// With "*" denied, a name without an exact entry could reach no
		// address, and is refused before its lookup.
		{"name with * denied", denyingPublic, "example.com", 443, sandbox.ErrDenied},
		{"name below a wildcard with * denied", denyingPublic, "a.example.net", 443, sandbox.ErrDenied},
		{"name without network and * denied", sandbox.Network{Open: true, Deny: denyingPublic.Deny}, "example.com", 443, sandbox.ErrDenied},
		{"exact name with * denied", denyingPublic, "db.example.com", 443, nil},
		{"address with * denied", denyingPublic, "10.0.0.9", 443, nil},
		{"host.internal with * denied", denyingPublic, "host.internal", 5432, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.network.CheckHost(tc.host, tc.port)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestNetworkCheckAddr(t *testing.T) {
	t.Parallel()

	hostAddrs := []netip.Addr{netip.MustParseAddr("203.0.114.7"), netip.MustParseAddr("192.168.1.5")}
	open := sandbox.Network{Open: true}
	listed := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort,
		"db.internal", "*.example.com", "10.1.2.3", "localhost", "169.254.169.254", "168.63.129.16",
		"64:ff9b::7f00:1", "fd00:ec2::23", "0.1.2.3")}
	denying := sandbox.Network{Open: true, Deny: destinations(t, 0, "8.8.8.8")}
	internal := sandbox.Network{Allow: destinations(t, sandbox.DefaultPort, "*", "host.internal:443")}
	denyingHost := sandbox.Network{Open: true, Deny: destinations(t, 0, "host.internal")}
	denyingLoopback := sandbox.Network{Allow: internal.Allow, Deny: destinations(t, 0, "127.0.0.1")}
	denyingPublic := sandbox.Network{Allow: listed.Allow, Deny: destinations(t, 0, "*")}

	for _, tc := range []struct {
		name    string
		network sandbox.Network
		host    string
		addr    string
		want    error
	}{
		{"public", open, "example.com", "1.1.1.1", nil},
		{"public IPv6", open, "example.com", "2606:4700::1111", nil},
		{"private", open, "example.com", "10.0.0.1", sandbox.ErrPrivateAddress},
		{"private in NAT64", open, "example.com", "64:ff9b::a00:1", sandbox.ErrPrivateAddress},
		{"shared range", open, "example.com", "100.64.0.1", sandbox.ErrPrivateAddress},
		{"unique local", open, "example.com", "fd12::1", sandbox.ErrPrivateAddress},
		{"loopback", open, "example.com", "127.0.0.1", sandbox.ErrThisHost},
		{"mapped loopback", open, "example.com", "::ffff:127.0.0.1", sandbox.ErrThisHost},
		{"loopback in 6to4", open, "example.com", "2002:7f00:1::", sandbox.ErrThisHost},
		{"address of the host", open, "example.com", "203.0.114.7", sandbox.ErrThisHost},
		{"metadata", open, "example.com", "169.254.169.254", sandbox.ErrHostAddress},
		{"zone", open, "example.com", "fe80::1%en0", sandbox.ErrHostAddress},
		{"exact name to a private address", listed, "db.internal", "10.0.0.9", nil},
		{"exact private address", listed, "10.1.2.3", "10.1.2.3", nil},
		{"wildcard to a private address", listed, "a.example.com", "10.0.0.9", sandbox.ErrPrivateAddress},
		{"wildcard to a public address", listed, "a.example.com", "1.1.1.1", nil},
		{"exact name to the host", listed, "db.internal", "192.168.1.5", sandbox.ErrThisHost},
		{"listed loopback", listed, "localhost", "127.0.0.1", sandbox.ErrThisHost},
		{"listed link-local metadata", listed, "169.254.169.254", "169.254.169.254", sandbox.ErrHostAddress},
		{"listed metadata in a public range", listed, "168.63.129.16", "168.63.129.16", sandbox.ErrHostAddress},
		{"listed IPv6 metadata", listed, "fd00:ec2::23", "fd00:ec2::23", sandbox.ErrHostAddress},
		{"listed loopback in NAT64", listed, "64:ff9b::7f00:1", "64:ff9b::7f00:1", sandbox.ErrThisHost},
		{"listed this network", listed, "0.1.2.3", "0.1.2.3", sandbox.ErrThisHost},
		{"denied address", denying, "good.example.com", "8.8.8.8", sandbox.ErrDenied},
		{"denied address in NAT64", denying, "good.example.com", "64:ff9b::808:808", sandbox.ErrDenied},
		// The hint to list host.internal does not help where the host
		// denies it.
		{"host where host.internal is denied", denyingHost, "example.com", "203.0.114.7", sandbox.ErrHostAddress},
		{"host where its loopback is denied", denyingLoopback, "example.com", "203.0.114.7", sandbox.ErrHostAddress},
		{"host.internal to loopback", internal, "host.internal", "127.0.0.1", nil},
		{"host.internal to IPv6 loopback", internal, "host.internal", "::1", nil},
		{"host.internal to the host", internal, "host.internal", "203.0.114.7", sandbox.ErrHostAddress},
		{"host.internal to a public address", internal, "host.internal", "1.1.1.1", sandbox.ErrHostAddress},
		{"public address denied by *", denyingPublic, "a.example.com", "1.1.1.1", sandbox.ErrDenied},
		{"exact private address with * denied", denyingPublic, "db.internal", "10.0.0.9", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.network.CheckAddr(tc.host, 443, netip.MustParseAddr(tc.addr), hostAddrs)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}
