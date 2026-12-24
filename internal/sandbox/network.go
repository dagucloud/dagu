// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"net/netip"
	"slices"
)

// Reasons for which a sandbox does not reach a destination.
var (
	ErrNotListed      = errors.New("the key network of the sandbox does not list it")
	ErrDenied         = errors.New("sandbox.deny_network of this host lists it")
	ErrHostAddress    = errors.New("it leads to this host, or to a loopback, link-local, multicast, or cloud metadata address")
	ErrPrivateAddress = errors.New("it leads to an address that is not public, which only an entry of network that names the host exactly allows")
	ErrInvalidHost    = errors.New("it is not a host name or an address")
	ErrNoAddress      = errors.New("its name does not resolve")
)

// Network decides which destinations a sandbox reaches (Spec 117,
// "Network"). Its zero value refuses every destination, as an empty list
// does.
type Network struct {
	// Open is true for a sandbox without the key network. It reaches every
	// public address.
	Open bool
	// Allow holds the entries of the key network.
	Allow []Destination
	// Deny holds the entries of sandbox.deny_network, which no sandbox
	// reaches.
	Deny []Destination
}

// CheckHost returns why a connection to host and port is refused before host
// is resolved, or nil. host is in the form that CanonicalHost gives.
func (n Network) CheckHost(host string, port int) error {
	switch {
	case matchesAny(n.Deny, host, port):
		return ErrDenied
	case !n.Open && !matchesAny(n.Allow, host, port):
		return ErrNotListed
	}
	return nil
}

// CheckAddr returns why a connection to host and port must not go to addr,
// an address that host resolves to, or nil. hostAddrs are the addresses of
// this host, without zones.
func (n Network) CheckAddr(host string, port int, addr netip.Addr, hostAddrs []netip.Addr) error {
	if addr.Zone() != "" {
		// Only a link-local address has a zone.
		return ErrHostAddress
	}
	addr = addr.Unmap()
	inner := embeddedAddr(addr)
	exact := func(d Destination) bool { return d.exact(host, port) }
	switch {
	case hostAddress(addr, hostAddrs), hostAddress(inner, hostAddrs):
		return ErrHostAddress
	case matchesAny(n.Deny, addr.String(), port), matchesAny(n.Deny, inner.String(), port):
		return ErrDenied
	case publicAddr(addr), slices.ContainsFunc(n.Allow, exact):
		return nil
	}
	return ErrPrivateAddress
}

func matchesAny(list []Destination, host string, port int) bool {
	return slices.ContainsFunc(list, func(d Destination) bool { return d.Matches(host, port) })
}
