//go:build linux

package main

import (
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"

	"github.com/mdlayher/vsock"
	"github.com/vishvananda/netlink"
	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/link/tun"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

const (
	device = "dagu0"
	nic    = 1
	mtu    = 65000
)

var (
	guestAddr = netip.MustParseAddr("198.18.0.1")
	dnsAddr   = netip.MustParseAddr("198.18.0.2")
)

// names gives each looked-up name an address that stands for it.
type names struct {
	mu     sync.Mutex
	next   netip.Addr
	byName map[string]netip.Addr
	byAddr map[netip.Addr]string
}

func (n *names) addr(name string) netip.Addr {
	n.mu.Lock()
	defer n.mu.Unlock()
	if a, ok := n.byName[name]; ok {
		return a
	}
	n.next = n.next.Next()
	n.byName[name], n.byAddr[n.next] = n.next, name
	return n.next
}

func (n *names) host(a netip.Addr) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if name, ok := n.byAddr[a]; ok {
		return name
	}
	return a.String()
}

// startNetwork makes the virtual interface. Its other end is a user-space
// TCP stack that asks the host for each connection.
func startNetwork() error {
	fd, err := tun.Open(device)
	if err != nil {
		return err
	}
	if err := configure(); err != nil {
		return err
	}
	link, err := fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: mtu})
	if err != nil {
		return err
	}
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if err := s.CreateNIC(nic, link); err != nil {
		return &tcpipError{err}
	}
	// The stack answers for every address, whatever the program dials.
	if err := s.SetPromiscuousMode(nic, true); err != nil {
		return &tcpipError{err}
	}
	if err := s.SetSpoofing(nic, true); err != nil {
		return &tcpipError{err}
	}
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nic}})

	table := &names{next: dnsAddr, byName: map[string]netip.Addr{}, byAddr: map[netip.Addr]string{}}
	forward := tcp.NewForwarder(s, 0, 1024, func(r *tcp.ForwarderRequest) {
		id := r.ID()
		host := table.host(id.Local.Addr())
		upstream, ok := dialHost(host, id.Local.Port())
		if !ok {
			r.Complete(true)
			return
		}
		var wq waiter.Queue
		ep, err := r.CreateEndpoint(&wq)
		if err != nil {
			r.Complete(true)
			_ = upstream.Close()
			return
		}
		r.Complete(false)
		splice(gonet.NewTCPConn(&wq, ep), upstream)
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, forward.HandlePacket)

	protocol := tcpip.FullAddress{NIC: nic, Addr: dnsAddr, Port: 53}
	if err := s.AddProtocolAddress(nic, tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: netip.PrefixFrom(dnsAddr, 32)}, stack.AddressProperties{}); err != nil {
		return &tcpipError{err}
	}
	pc, err := gonet.DialUDP(s, &protocol, nil, ipv4.ProtocolNumber)
	if err != nil {
		return err
	}
	go serveDNS(pc, table)
	return nil
}

type tcpipError struct{ err tcpip.Error }

func (e *tcpipError) Error() string { return e.err.String() }

func configure() error {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return err
	}
	if err := netlink.LinkSetUp(lo); err != nil {
		return err
	}
	l, err := netlink.LinkByName(device)
	if err != nil {
		return err
	}
	addr, err := netlink.ParseAddr(guestAddr.String() + "/15")
	if err != nil {
		return err
	}
	if err := netlink.AddrAdd(l, addr); err != nil {
		return err
	}
	if err := netlink.LinkSetMTU(l, mtu); err != nil {
		return err
	}
	if err := netlink.LinkSetUp(l); err != nil {
		return err
	}
	all := &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}
	if err := netlink.RouteAdd(&netlink.Route{LinkIndex: l.Attrs().Index, Dst: all}); err != nil {
		return err
	}
	_ = os.Remove("/etc/resolv.conf")
	if err := os.WriteFile("/etc/resolv.conf", []byte("nameserver "+dnsAddr.String()+"\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile("/etc/hosts", []byte("127.0.0.1 localhost\n"), 0o644)
}

func dialHost(host string, port uint16) (net.Conn, bool) {
	c, err := vsock.Dial(vsock.Host, wire.DialPort, nil)
	if err != nil {
		return nil, false
	}
	answer := make([]byte, 1)
	if json.NewEncoder(c).Encode(wire.Dial{Host: host, Port: port}) != nil {
		_ = c.Close()
		return nil, false
	}
	if _, err := io.ReadFull(c, answer); err != nil || answer[0] != 1 {
		_ = c.Close()
		return nil, false
	}
	return c, true
}

type halfCloser interface{ CloseWrite() error }

func splice(a, b net.Conn) {
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if h, ok := dst.(halfCloser); ok {
			_ = h.CloseWrite()
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { pipe(a, b) })
	wg.Go(func() { pipe(b, a) })
	go func() { wg.Wait(); _ = a.Close(); _ = b.Close() }()
}

func serveDNS(pc net.Conn, table *names) {
	c := pc.(*gonet.UDPConn)
	buf := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
			continue
		}
		q := m.Questions[0]
		m.Header = dnsmessage.Header{ID: m.ID, Response: true, RecursionDesired: m.RecursionDesired, RecursionAvailable: true}
		m.Answers, m.Authorities, m.Additionals = nil, nil, nil
		if q.Type == dnsmessage.TypeA {
			name := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 60},
				Body:   &dnsmessage.AResource{A: table.addr(name).As4()},
			}}
		}
		if out, err := m.Pack(); err == nil {
			_, _ = c.WriteTo(out, from)
		}
	}
}
