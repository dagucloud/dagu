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
	ErrThisHost       = errors.New("it leads to this host; to reach a service on its loopback interface, list host.internal with this port in network, and connect to host.internal")
	ErrPrivateAddress = errors.New("it leads to an address that is not public, which only an entry of network that names the host exactly allows")
	ErrInvalidHost    = errors.New("it is not a host name or an address")
	ErrNoAddress      = errors.New("its name does not resolve")
)

// Network decides which destinations a sandbox reaches (Spec 117,
// "Network"). Its zero value refuses every destination, as an empty list
// does.
type Network struct {
	// Open is true for a sandbox without the key network. It reaches every
	// public address, as with the entry "*".
	Open bool
	// Allow holds the entries of the key network.
	Allow []Destination
	// Deny holds the entries of sandbox.deny_network, which no sandbox
	// reaches.
	Deny []Destination
}

// CheckHost returns why a connection to host and port is refused before host
// is resolved, or nil. host is in the form that CanonicalHost gives. Only an
// entry that names host.internal with the port reaches it: no wildcard, and
// not "*".
func (n Network) CheckHost(host string, port int) error {
	switch {
	case matchesAny(n.Deny, host, port):
		return ErrDenied
	case host == HostInternal:
		if !slices.ContainsFunc(n.Allow, func(d Destination) bool { return d.exact(host, port) }) {
			return ErrNotListed
		}
	case !n.Open && !slices.ContainsFunc(n.Allow, isPublic) && !matchesAny(n.Allow, host, port):
		return ErrNotListed
	}
	return nil
}

// CheckAddr returns why a connection to host and port must not go to addr,
// an address that host resolves to, or nil. hostAddrs are the addresses of
// this host, without zones. host.internal leads to a loopback address only,
// and no other host does.
func (n Network) CheckAddr(host string, port int, addr netip.Addr, hostAddrs []netip.Addr) error {
	if addr.Zone() != "" {
		// Only a link-local address has a zone.
		return ErrHostAddress
	}
	addr = addr.Unmap()
	inner := embeddedAddr(addr)
	if host == HostInternal {
		switch {
		case !addr.IsLoopback():
			return ErrHostAddress
		case n.deniesAddr(addr, port):
			return ErrDenied
		}
		return nil
	}
	exact := func(d Destination) bool { return d.exact(host, port) }
	switch {
	case ownAddress(addr, hostAddrs), ownAddress(inner, hostAddrs):
		// The program may look for a service of the host, unless the host
		// denies that too.
		if matchesAny(n.Deny, HostInternal, port) {
			return ErrHostAddress
		}
		return ErrThisHost
	case linkAddress(addr), linkAddress(inner):
		return ErrHostAddress
	case n.deniesAddr(addr, port), n.deniesAddr(inner, port):
		return ErrDenied
	case publicAddr(addr), slices.ContainsFunc(n.Allow, exact):
		return nil
	}
	return ErrPrivateAddress
}

// deniesAddr reports whether sandbox.deny_network names addr, without a
// zone and unmapped, on port: by the address, or with "*" for a public one.
func (n Network) deniesAddr(addr netip.Addr, port int) bool {
	return matchesAny(n.Deny, addr.String(), port) || publicAddr(addr) && slices.ContainsFunc(n.Deny, isPublic)
}

func matchesAny(list []Destination, host string, port int) bool {
	return slices.ContainsFunc(list, func(d Destination) bool { return d.Matches(host, port) })
}

func isPublic(d Destination) bool { return d.public }
