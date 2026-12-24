// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package egress connects the programs in a sandbox to the network of the
// host, by the rules of Spec 117, "Network".
//
// Each TCP connection that a program in the sandbox opens reaches the host as
// a network stream of package wire. The server checks the destination before
// it resolves the name, and again for each address that the name resolves
// to, and dials exactly the address that it checked. It resolves a name as a
// fully qualified one, without the search domains of the host. The name
// host.internal is never resolved: it leads to the loopback interface of the
// host. The server answers init with the reason for a refusal, and init
// reports the refusal to the commands that run in the sandbox.
package egress

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// maxConns bounds the connections of one sandbox that are open at once,
	// so that a sandbox cannot take all the descriptors of the host.
	maxConns = 1024
	// requestTimeout bounds the wait for the destination of a stream.
	requestTimeout = 10 * time.Second
	// connectTimeout bounds the lookup of a name and the dials of its
	// addresses.
	connectTimeout = 30 * time.Second
	// minDialTime is the least time that a dial of one address gets, as in
	// package net.
	minDialTime = 2 * time.Second
)

// loopback holds the addresses to which sandbox.HostInternal leads, in the
// order in which they are dialed.
var loopback = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}

// Server answers the network streams of one sandbox.
type Server struct {
	network sandbox.Network
	slots   chan struct{}

	lookup    func(ctx context.Context, host string) ([]netip.Addr, error)
	dial      func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	hostAddrs func() ([]netip.Addr, error)
}

// New returns a server that lets a sandbox reach what network allows.
func New(network sandbox.Network) *Server {
	var dialer net.Dialer
	return &Server{
		network: network,
		slots:   make(chan struct{}, maxConns),
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		dial: func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", addr.String())
		},
		hostAddrs: interfaceAddrs,
	}
}

// Serve answers a network stream whose hello was read. It reads the
// destination, answers init, and carries the bytes of the connection until
// either side ends it. It closes the stream, and it ends at once when ctx is
// done. A refusal is not an error. An error is a stream that breaks the
// protocol, or a failure of the host.
func (s *Server) Serve(ctx context.Context, stream net.Conn) error {
	defer func() { _ = stream.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()
	answers := wire.NewWriter(stream)
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		_ = answers.Write(wire.Answer{Err: wire.ErrUnreachable})
		return fmt.Errorf("the sandbox has %d connections open, the most that it can", maxConns)
	}

	if err := stream.SetReadDeadline(time.Now().Add(requestTimeout)); err != nil {
		return err
	}
	m, err := wire.NewHostReader(stream).Read()
	if err != nil {
		return err
	}
	dial, ok := m.(wire.Dial)
	if !ok {
		return fmt.Errorf("%w: %T instead of Dial", wire.ErrProtocol, m)
	}
	if err := stream.SetReadDeadline(time.Time{}); err != nil {
		return err
	}

	hostAddrs, err := s.hostAddrs()
	if err != nil {
		err = fmt.Errorf("list the addresses of this host: %w", err)
		return errors.Join(err, answers.Write(wire.Answer{Err: wire.ErrUnreachable}))
	}
	remote, reason := s.connect(ctx, dial.Host, dial.Port, hostAddrs)
	if reason != nil {
		return answers.Write(wire.Answer{Err: reason})
	}
	if err := answers.Write(wire.Answer{}); err != nil {
		_ = remote.Close()
		return err
	}
	stopRemote := context.AfterFunc(ctx, func() { _ = remote.Close() })
	defer stopRemote()
	wire.Splice(stream, remote)
	return nil
}

// connect returns a connection to host and port, or the reason why there is
// none: a reason for a refusal of package sandbox, or wire.ErrUnreachable.
// hostAddrs are the addresses of this host.
func (s *Server) connect(ctx context.Context, host string, port int, hostAddrs []netip.Addr) (net.Conn, error) {
	host, err := sandbox.CanonicalHost(host)
	if err != nil {
		return nil, err
	}
	if err := s.network.CheckHost(host, port); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	var addrs []netip.Addr
	literal, err := netip.ParseAddr(host)
	switch {
	case host == sandbox.HostInternal:
		addrs = loopback
	case err == nil:
		addrs = []netip.Addr{literal}
	default:
		// The name is looked up as a rooted name, so that the search domains
		// of the host do not lead it to a name that was not checked.
		addrs, err = s.lookup(ctx, host+".")
		dnsErr, _ := errors.AsType[*net.DNSError](err)
		switch {
		case err == nil && len(addrs) == 0, dnsErr != nil && dnsErr.IsNotFound:
			return nil, sandbox.ErrNoAddress
		case err != nil:
			// The name may exist, as when the resolver timed out.
			return nil, wire.ErrUnreachable
		}
	}
	var allowed []netip.Addr
	var refusal error
	for _, addr := range addrs {
		if err := s.network.CheckAddr(host, port, addr, hostAddrs); err != nil {
			refusal = cmp.Or(refusal, err)
			continue
		}
		allowed = append(allowed, addr.Unmap())
	}
	if len(allowed) == 0 {
		return nil, refusal
	}
	deadline, _ := ctx.Deadline()
	for i, addr := range allowed {
		// Each address gets a share of the time left, so that one that drops
		// packets leaves time for the next.
		left := time.Until(deadline)
		share := max(left/time.Duration(len(allowed)-i), min(left, minDialTime))
		attempt, cancel := context.WithTimeout(ctx, share)
		conn, err := s.dial(attempt, netip.AddrPortFrom(addr, uint16(port))) //nolint:gosec // wire bounds the port.
		cancel()
		if err == nil {
			return conn, nil
		}
	}
	// No allowed address answered, as it can happen on the host.
	return nil, wire.ErrUnreachable
}

// interfaceAddrs returns the addresses of the interfaces of this host.
func interfaceAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	list := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if ipNet, ok := a.(*net.IPNet); ok {
			if addr, ok := netip.AddrFromSlice(ipNet.IP); ok {
				list = append(list, addr.Unmap())
			}
		}
	}
	return list, nil
}
