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
	ErrNotListed    = errors.New("the network list of the sandbox does not name it")
	ErrDenied       = errors.New("sandbox.deny_network of this host names it")
	ErrHostAddress  = errors.New("it is an address of this host, its link, or its cloud metadata")
	ErrPrivateRange = errors.New("it is not a public address; name it exactly in network to reach it")
)

// Network decides which destinations a sandbox reaches.
type Network struct {
	// Open is true for a sandbox without the key network, which reaches every
	// public address.
	Open bool
	// Allow are the entries of the key network.
	Allow []Destination
	// Deny are the entries of sandbox.deny_network.
	Deny []Destination
}

// CheckName returns why the host, a name or an address as a program wrote it,
// must not be resolved or dialed, or nil.
func (n Network) CheckName(host string, port int) error {
	if matches(n.Deny, host, port) {
		return ErrDenied
	}
	if !n.Open && !matches(n.Allow, host, port) {
		return ErrNotListed
	}
	return nil
}

// CheckAddr returns why addr, an address that the host stands for, must not be
// dialed, or nil. hostAddrs are the addresses of the interfaces of this host.
func (n Network) CheckAddr(host string, port int, addr netip.Addr, hostAddrs []netip.Addr) error {
	if err := n.CheckName(host, port); err != nil {
		return err
	}
	inner := embeddedAddr(addr)
	switch {
	case addr.Zone() != "", inner.IsLoopback(), inner.IsUnspecified(), inner.IsMulticast(), inner.IsLinkLocalUnicast(),
		slices.Contains(hostAddrs, inner), slices.Contains(metadataAddrs, inner):
		return ErrHostAddress
	case matches(n.Deny, inner.String(), port), matches(n.Deny, addr.String(), port):
		return ErrDenied
	case publicAddr(addr):
		return nil
	}
	exact := func(d Destination) bool { return !d.Wildcard && d.Matches(host, port) }
	if !slices.ContainsFunc(n.Allow, exact) {
		return ErrPrivateRange
	}
	return nil
}

func matches(list []Destination, host string, port int) bool {
	return slices.ContainsFunc(list, func(d Destination) bool { return d.Matches(host, port) })
}
