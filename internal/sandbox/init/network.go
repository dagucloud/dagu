// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/link/nested"
	"gvisor.dev/gvisor/pkg/tcpip/link/tun"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// The virtual network of the sandbox. The kernel of the sandbox sends every
// packet to the interface dagu0. At its other end, a TCP/IP stack in init
// answers for every address: it answers name lookups, and takes each TCP
// connection to the host over a network stream.
//
//	program -> kernel -> dagu0 -> stack of init -> network stream -> host
const (
	deviceName = "dagu0"
	deviceMTU  = 65000
	nicID      = 1
	// maxPending bounds the connections that wait for the host at once.
	maxPending = 1024
)

var (
	guest4   = netip.MustParsePrefix("198.18.0.1/15")
	guest6   = netip.MustParsePrefix("2001:2::1/48")
	dns4     = netip.MustParseAddr("198.18.0.2")
	standIns = netip.MustParsePrefix("198.19.0.0/16")
)

// network carries the TCP connections of the sandbox to the host.
type network struct {
	dial    func(wire.Kind) (net.Conn, error)
	refused func(wire.Refused)
	names   *names
}

// startNetwork makes the interface of the sandbox and its other end. dial
// opens a stream to the host, and refused tells the commands of a refusal.
func startNetwork(dial func(wire.Kind) (net.Conn, error), refused func(wire.Refused)) error {
	fd, err := tun.Open(deviceName)
	if err != nil {
		return fmt.Errorf("open %s: %w", deviceName, err)
	}
	// No command gets the interface's other end.
	syscall.CloseOnExec(fd)
	if err := configureKernel(); err != nil {
		return err
	}
	if err := writeResolvConf(); err != nil {
		return err
	}

	link, err := fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: deviceMTU})
	if err != nil {
		return err
	}
	n := &network{dial: dial, refused: refused, names: newNames(standIns, time.Now)}
	_, err = n.newStack(link)
	return err
}

// newStack returns a TCP/IP stack that answers the packets of link: it takes
// each TCP connection to the host, and answers DNS.
func (n *network) newStack(link stack.LinkEndpoint) (*stack.Stack, error) {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if err := s.CreateNIC(nicID, newNoICMP(link)); err != nil {
		return nil, stackError("make the interface", err)
	}
	// The stack answers for every address that a program dials.
	if err := s.SetPromiscuousMode(nicID, true); err != nil {
		return nil, stackError("answer for every address", err)
	}
	if err := s.SetSpoofing(nicID, true); err != nil {
		return nil, stackError("answer from every address", err)
	}
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
		{Destination: header.IPv6EmptySubnet, NIC: nicID},
	})

	forwarder := tcp.NewForwarder(s, 0, maxPending, n.forward)
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, forwarder.HandlePacket)

	dnsAddr := tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: tcpip.AddrFrom4(dns4.As4()).WithPrefix()}
	if err := s.AddProtocolAddress(nicID, dnsAddr, stack.AddressProperties{}); err != nil {
		return nil, stackError("add the address of DNS", err)
	}
	dns, err := gonet.DialUDP(s, &tcpip.FullAddress{NIC: nicID, Addr: dnsAddr.AddressWithPrefix.Address, Port: 53}, nil, ipv4.ProtocolNumber)
	if err != nil {
		return nil, fmt.Errorf("listen for DNS: %w", err)
	}
	go n.serveDNS(dns)
	return s, nil
}

// configureKernel brings loopback and dagu0 up, gives dagu0 the addresses of
// the sandbox, and routes every address to it.
func configureKernel() error {
	nl, err := openRtnetlink()
	if err != nil {
		return err
	}
	defer nl.close()
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return err
	}
	device, err := net.InterfaceByName(deviceName)
	if err != nil {
		return err
	}
	steps := []struct {
		what string
		do   func() error
	}{
		{"bring lo up", func() error { return nl.linkUp(lo.Index, 0) }},
		{"bring " + deviceName + " up", func() error { return nl.linkUp(device.Index, deviceMTU) }},
		{"add " + guest4.String(), func() error { return nl.addAddr(device.Index, guest4) }},
		{"add " + guest6.String(), func() error { return nl.addAddr(device.Index, guest6) }},
		{"route IPv4", func() error { return nl.addDefaultRoute(device.Index, netip.IPv4Unspecified()) }},
		{"route IPv6", func() error { return nl.addDefaultRoute(device.Index, netip.IPv6Unspecified()) }},
	}
	for _, step := range steps {
		if err := step.do(); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}

// writeResolvConf makes programs ask the DNS of init. It replaces a link at
// /etc/resolv.conf instead of following it.
func writeResolvConf() error {
	const resolvConf = "/etc/resolv.conf"
	if err := os.MkdirAll("/etc", 0o755); err != nil { //nolint:gosec // every user reads /etc.
		return err
	}
	if err := os.Remove(resolvConf); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(resolvConf, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644) //nolint:gosec // every program reads it.
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "nameserver %s\n", dns4)
	return errors.Join(err, f.Close())
}

// forward takes a connection that a program opens to the host, and completes
// it once the host connected it.
func (n *network) forward(r *tcp.ForwarderRequest) {
	id := r.ID()
	addr, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	host := addr.Unmap().String()
	if standIns.Contains(addr) {
		name, ok := n.names.name(addr)
		if !ok {
			// No program got the address from a lookup.
			r.Complete(true)
			return
		}
		host = name
	}
	port := int(id.LocalPort)
	stream, err := openStream(n.dial, wire.KindNetwork, wire.Dial{Host: host, Port: port})
	if err != nil {
		// The commands hear of a refusal before the program sees the reset,
		// after which its command can end.
		if refusal, ok := errors.AsType[refusalError](err); ok {
			n.refused(wire.Refused{Host: host, Port: port, Reason: refusal.reason})
		} else if !errors.Is(err, wire.ErrUnreachable) {
			log.Printf("connect to %s: %v", net.JoinHostPort(host, fmt.Sprint(port)), err)
		}
		r.Complete(true)
		return
	}
	var queue waiter.Queue
	ep, tcpErr := r.CreateEndpoint(&queue)
	if tcpErr != nil {
		r.Complete(true)
		_ = stream.Close()
		return
	}
	r.Complete(false)
	wire.Splice(gonet.NewTCPConn(&queue, ep), stream)
}

// refusalError is an answer of the host that refuses a destination.
type refusalError struct{ reason error }

func (e refusalError) Error() string { return e.reason.Error() }

// openStream opens a stream of a kind to the host with dial, asks for a
// connection with request, and returns the stream that carries it.
func openStream(dial func(wire.Kind) (net.Conn, error), kind wire.Kind, request wire.Message) (net.Conn, error) {
	stream, err := dial(kind)
	if err != nil {
		return nil, err
	}
	m, err := func() (wire.Message, error) {
		if err := wire.NewWriter(stream).Write(request); err != nil {
			return nil, err
		}
		return wire.NewInitReader(stream).Read()
	}()
	if err == nil {
		answer, ok := m.(wire.Answer)
		switch {
		case !ok:
			err = fmt.Errorf("%w: %T instead of Answer", wire.ErrProtocol, m)
		case errors.Is(answer.Err, wire.ErrUnreachable):
			err = answer.Err
		case answer.Err != nil:
			err = refusalError{answer.Err}
		}
	}
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	return stream, nil
}

// serveDNS answers the queries that come to conn.
func (n *network) serveDNS(conn *gonet.UDPConn) {
	buf := make([]byte, 65535)
	for {
		size, from, err := conn.ReadFrom(buf)
		if err != nil {
			log.Printf("DNS: %v", err)
			return
		}
		response, err := answer(buf[:size], n.names)
		if err != nil {
			log.Printf("DNS: %v", err)
			continue
		}
		if response != nil {
			_, _ = conn.WriteTo(response, from)
		}
	}
}

func stackError(what string, err tcpip.Error) error {
	return fmt.Errorf("%s: %s", what, err)
}

// noICMP keeps the stack from sending ICMP, so that no address answers a ping
// and no error reaches a program but a refused connection.
type noICMP struct{ nested.Endpoint }

func newNoICMP(link stack.LinkEndpoint) *noICMP {
	e := &noICMP{}
	e.Init(link, e)
	return e
}

// WritePackets drops the ICMP packets of pkts.
func (e *noICMP) WritePackets(pkts stack.PacketBufferList) (int, tcpip.Error) {
	var kept stack.PacketBufferList
	dropped := 0
	for _, pkt := range pkts.AsSlice() {
		if pkt.TransportProtocolNumber == header.ICMPv4ProtocolNumber || pkt.TransportProtocolNumber == header.ICMPv6ProtocolNumber {
			dropped++
			continue
		}
		kept.PushBack(pkt)
	}
	n, err := e.Endpoint.WritePackets(kept)
	return n + dropped, err
}
