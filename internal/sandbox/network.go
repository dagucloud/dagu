// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
)

// Reasons for which a sandbox does not reach a destination.
var (
	ErrNotListed      = errors.New("the key network of the sandbox does not list it")
	ErrDenied         = errors.New("sandbox.deny_network of this host lists it")
	ErrHostAddress    = errors.New("it leads to this host, or to a loopback, link-local, multicast, or cloud metadata address")
	ErrThisHost       = errors.New(`it leads to this host, which a sandbox reaches only as host.internal on a port that network lists with it; list "*" beside it for the Internet`)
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

// NetworkOf returns what a sandbox with the key network reaches on a host
// that denies deny.
func NetworkOf(network, deny []string) (Network, error) {
	n := Network{Open: network == nil}
	for _, entry := range network {
		d, err := ParseDestination(entry, DefaultPort)
		if err != nil {
			return Network{}, fmt.Errorf("the network entry %q: %w", entry, err)
		}
		n.Allow = append(n.Allow, d)
	}
	for _, entry := range deny {
		d, err := ParseDestination(entry, 0)
		if err != nil {
			return Network{}, fmt.Errorf("the entry %q of sandbox.deny_network: %w", entry, err)
		}
		n.Deny = append(n.Deny, d)
	}
	return n, nil
}

// CheckHost returns why a connection to host and port is refused before host
// is resolved, or nil. host is in the form that CanonicalHost gives. Only an
// entry that names host.internal with the port reaches it: no wildcard, and
// not "*". A name that each of its addresses would be refused for is refused
// here, so that its lookup carries nothing out of the sandbox. Whether
// network lists an address, CheckAddr tells.
func (n Network) CheckHost(host string, port int) error {
	exact := slices.ContainsFunc(n.Allow, func(d Destination) bool { return d.exact(host, port) })
	switch {
	case matchesAny(n.Deny, host, port), host == HostInternal && n.deniesHostInternal(port):
		return ErrDenied
	case host == HostInternal && !exact:
		return ErrThisHost
	case !isAddr(host) && !n.lists(host, port):
		return ErrNotListed
	case !exact && !isAddr(host) && slices.ContainsFunc(n.Deny, isPublic):
		// Without an exact entry, a name leads to public addresses only,
		// which "*" denies.
		return ErrDenied
	}
	return nil
}

// CheckAddr returns why a connection to host and port, which CheckHost
// allowed, must not go to addr, an address that host resolves to, or nil.
// hostAddrs are the addresses of this host, without zones. host.internal
// leads to a loopback address only, and no other host does. For host that
// is an address, ErrNotListed comes after the reasons that an entry of the
// address would not remove.
func (n Network) CheckAddr(host string, port int, addr netip.Addr, hostAddrs []netip.Addr) error {
	if addr.Zone() != "" {
		// Only a link-local address has a zone.
		return ErrHostAddress
	}
	addr = addr.Unmap()
	inner := embeddedAddr(addr)
	if host == HostInternal {
		if !addr.IsLoopback() {
			return ErrHostAddress
		}
		return nil
	}
	exact := func(d Destination) bool { return d.exact(host, port) }
	switch {
	case ownAddress(addr, hostAddrs), ownAddress(inner, hostAddrs):
		// The program may look for a service of the host, unless the host
		// denies that too.
		if n.deniesHostInternal(port) {
			return ErrHostAddress
		}
		return ErrThisHost
	case linkAddress(addr), linkAddress(inner):
		return ErrHostAddress
	case n.deniesAddr(addr, port), n.deniesAddr(inner, port):
		return ErrDenied
	case isAddr(host) && !n.lists(host, port):
		return ErrNotListed
	case publicAddr(addr), slices.ContainsFunc(n.Allow, exact):
		return nil
	}
	return ErrPrivateAddress
}

// AllowingEntry returns the entry of the key network that allows a
// connection to host and port that a sandbox refused for reason, in the form
// in which the YAML writes it: without port 443, and with an IPv6 address in
// brackets when it has a port. A connection to this host, which a loopback or
// unspecified address leads to too, is allowed as host.internal on the port.
// It returns "" where no entry removes the reason, as for a cloud metadata
// address, or one that sandbox.deny_network lists.
func AllowingEntry(host string, port int, reason error) string {
	host, err := CanonicalHost(host)
	switch {
	case err != nil:
		return ""
	case errors.Is(reason, ErrThisHost):
		host = HostInternal
	case !errors.Is(reason, ErrNotListed) && !errors.Is(reason, ErrPrivateAddress):
		return ""
	}
	if port == DefaultPort && host != HostInternal {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// lists reports whether network names host on port, or stands for every
// public address, as "*" and a sandbox without network do.
func (n Network) lists(host string, port int) bool {
	return n.Open || slices.ContainsFunc(n.Allow, isPublic) || matchesAny(n.Allow, host, port)
}

// deniesAddr reports whether sandbox.deny_network names addr, without a
// zone and unmapped, on port: by the address, or with "*" for a public one.
func (n Network) deniesAddr(addr netip.Addr, port int) bool {
	return matchesAny(n.Deny, addr.String(), port) || publicAddr(addr) && slices.ContainsFunc(n.Deny, isPublic)
}

// deniesHostInternal reports whether sandbox.deny_network refuses
// host.internal on port: by that name, or by a loopback address, since
// host.internal is the loopback interface of the host.
func (n Network) deniesHostInternal(port int) bool {
	return slices.ContainsFunc(n.Deny, func(d Destination) bool {
		if addr, err := netip.ParseAddr(d.host); err == nil && addr.IsLoopback() {
			// An entry with an address names it on the ports of the entry.
			return d.Matches(d.host, port)
		}
		return d.Matches(HostInternal, port)
	})
}

func matchesAny(list []Destination, host string, port int) bool {
	return slices.ContainsFunc(list, func(d Destination) bool { return d.Matches(host, port) })
}

func isPublic(d Destination) bool { return d.public }
