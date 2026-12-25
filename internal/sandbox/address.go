// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"net/netip"
	"slices"
)

// specialPrefixes are the special-purpose ranges of the IANA registries that
// IsGlobalUnicast accepts and that are not addresses of the internet.
var specialPrefixes = []netip.Prefix{
	thisNetwork,
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (carrier-grade NAT)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and the broadcast address
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001::/23"),       // IETF protocol assignments, Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("3fff::/20"),       // documentation
	netip.MustParsePrefix("5f00::/16"),       // segment routing
}

var (
	// thisNetwork is 0.0.0.0/8, which Linux reaches on this host for
	// 0.0.0.0, and which no host on the internet has.
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// nat64Prefix is the well-known NAT64 prefix: the last 32 bits are an IPv4
	// address (RFC 6052).
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	// sixToFourPrefix is the 6to4 prefix: the 32 bits after it are an IPv4
	// address (RFC 3056).
	sixToFourPrefix = netip.MustParsePrefix("2002::/16")
	// globalUnicast6 is the only IPv6 range that IANA allocates for global
	// unicast. The rest is reserved, such as ::/96, which embeds an IPv4
	// address, and the site-local fec0::/10.
	globalUnicast6 = netip.MustParsePrefix("2000::/3")
)

// metadataAddrs are the addresses at which cloud providers serve the
// credentials of a host, outside the link-local range.
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("fd00:ec2::254"),   // AWS instance metadata
	netip.MustParseAddr("fd00:ec2::23"),    // AWS EKS Pod Identity Agent
	netip.MustParseAddr("fd20:ce::254"),    // Google Cloud
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
	netip.MustParseAddr("168.63.129.16"),   // Azure
	netip.MustParseAddr("192.0.0.192"),     // Oracle Cloud
}

// ownAddress reports whether addr, without a zone and unmapped, leads to this
// host: a loopback or unspecified address, an address of 0.0.0.0/8, or an
// address of this host.
func ownAddress(addr netip.Addr, hostAddrs []netip.Addr) bool {
	return addr.IsLoopback() || addr.IsUnspecified() || thisNetwork.Contains(addr) || slices.Contains(hostAddrs, addr)
}

// linkAddress reports whether addr, without a zone and unmapped, leads to the
// link of this host or to the services of its cloud: a multicast or
// link-local address, or a cloud metadata address.
func linkAddress(addr netip.Addr) bool {
	return addr.IsMulticast() || addr.IsLinkLocalUnicast() || slices.Contains(metadataAddrs, addr)
}

// publicAddr reports whether addr, without a zone and unmapped, is an
// address of the internet: not loopback, private, link-local, multicast,
// unspecified, special-purpose or reserved. A NAT64 or 6to4 address is public
// when the IPv4 address in it is.
func publicAddr(addr netip.Addr) bool {
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range specialPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	if inner := embeddedAddr(addr); inner != addr {
		return publicAddr(inner)
	}
	return addr.Is4() || globalUnicast6.Contains(addr)
}

// embeddedAddr returns the IPv4 address that a NAT64 or 6to4 address leads
// to, or addr itself. addr is unmapped.
func embeddedAddr(addr netip.Addr) netip.Addr {
	raw := addr.As16()
	switch {
	case nat64Prefix.Contains(addr):
		return netip.AddrFrom4([4]byte(raw[12:16]))
	case sixToFourPrefix.Contains(addr):
		return netip.AddrFrom4([4]byte(raw[2:6]))
	default:
		return addr
	}
}
