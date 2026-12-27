// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

func TestNamesReuseOldAddresses(t *testing.T) {
	now := time.Unix(0, 0)
	// A prefix of four addresses has two that can stand for names.
	n := newNames(netip.MustParsePrefix("198.19.0.0/30"), func() time.Time { return now })
	a, err := n.addr("a.example")
	require.NoError(t, err)
	b, err := n.addr("b.example")
	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("198.19.0.1"), netip.MustParseAddr("198.19.0.2")}, []netip.Addr{a, b})
	again, err := n.addr("a.example")
	require.NoError(t, err)
	assert.Equal(t, a, again)

	_, err = n.addr("c.example")
	require.ErrorIs(t, err, errNamesFull, "an address that a program may still use is not reused")

	now = now.Add(reuseAfter)
	name, ok := n.name(a)
	require.True(t, ok)
	assert.Equal(t, "a.example", name)
	c, err := n.addr("c.example")
	require.NoError(t, err)
	assert.Equal(t, b, c, "the address used longest ago goes first")
	name, _ = n.name(b)
	assert.Equal(t, "c.example", name)
}

func TestAnswer(t *testing.T) {
	n := newNames(standIns, time.Now)
	query := func(name string, typ dnsmessage.Type) dnsmessage.Message {
		t.Helper()
		q := dnsmessage.Message{
			Header:    dnsmessage.Header{ID: 7, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET}},
		}
		packed, err := q.Pack()
		require.NoError(t, err)
		response, err := answer(packed, n)
		require.NoError(t, err)
		var m dnsmessage.Message
		require.NoError(t, m.Unpack(response))
		assert.Equal(t, uint16(7), m.ID)
		assert.True(t, m.Response)
		return m
	}
	addrOf := func(m dnsmessage.Message) netip.Addr {
		t.Helper()
		require.Len(t, m.Answers, 1)
		switch body := m.Answers[0].Body.(type) {
		case *dnsmessage.AResource:
			return netip.AddrFrom4(body.A)
		case *dnsmessage.AAAAResource:
			return netip.AddrFrom16(body.AAAA)
		}
		t.Fatalf("an answer of %T", m.Answers[0].Body)
		return netip.Addr{}
	}

	// A name that exists and one that does not get the same kind of answer.
	for _, name := range []string{"example.com.", "no-such-name.invalid."} {
		m := query(name, dnsmessage.TypeA)
		assert.Equal(t, dnsmessage.RCodeSuccess, m.RCode)
		assert.True(t, standIns.Contains(addrOf(m)), name)
		m = query(name, dnsmessage.TypeAAAA)
		assert.Equal(t, dnsmessage.RCodeSuccess, m.RCode)
		assert.Empty(t, m.Answers)
	}
	assert.Equal(t, addrOf(query("EXAMPLE.com.", dnsmessage.TypeA)), addrOf(query("example.com.", dnsmessage.TypeA)))
	assert.Equal(t, netip.MustParseAddr("127.0.0.1"), addrOf(query("localhost.", dnsmessage.TypeA)))
	assert.Equal(t, netip.MustParseAddr("::1"), addrOf(query("db.localhost.", dnsmessage.TypeAAAA)))
	assert.Equal(t, dnsmessage.RCodeNameError, query("my_host.example.", dnsmessage.TypeA).RCode)

	response, err := answer([]byte{1, 2, 3}, n)
	require.NoError(t, err)
	assert.Nil(t, response, "a message that is not a query gets no response")
}

// answering returns a dial of network streams on which the host answers Dial
// with answer, and then sends the bytes "hello".
func answering(t *testing.T, answer wire.Message) func(wire.Kind) (net.Conn, error) {
	return func(wire.Kind) (net.Conn, error) {
		initEnd, hostEnd := net.Pipe()
		t.Cleanup(func() { _ = hostEnd.Close() })
		go func() {
			if _, err := wire.NewHostReader(hostEnd).Read(); err != nil {
				return
			}
			_ = wire.NewWriter(hostEnd).Write(answer)
			_, _ = hostEnd.Write([]byte("hello"))
		}()
		return initEnd, nil
	}
}

func TestConnectAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		answer wire.Message
		// refusal is the reason of a refusal, and want any other error.
		refusal, want error
	}{
		"connected":     {answer: wire.Answer{}},
		"unreachable":   {answer: wire.Answer{Err: wire.ErrUnreachable}, want: wire.ErrUnreachable},
		"refused":       {answer: wire.Answer{Err: sandbox.ErrDenied}, refusal: sandbox.ErrDenied},
		"not an answer": {answer: wire.Stdin("x"), want: wire.ErrProtocol},
	} {
		stream, err := openStream(answering(t, tc.answer), wire.KindNetwork, wire.Dial{Host: "example.com", Port: 443})
		refusal, refused := errors.AsType[refusalError](err)
		switch {
		case tc.refusal != nil:
			require.True(t, refused, name)
			assert.Equal(t, tc.refusal, refusal.reason, name)
		case tc.want != nil:
			assert.ErrorIs(t, err, tc.want, name)
			assert.False(t, refused, name)
		default:
			require.NoError(t, err, name)
			got := make([]byte, 5)
			_, err := io.ReadFull(stream, got)
			require.NoError(t, err)
			assert.Equal(t, "hello", string(got), "the stream carries the connection after Answer")
			require.NoError(t, stream.Close())
		}
	}
}

// testStack returns the link of a stack of n, at which the test plays the
// kernel of the sandbox.
func testStack(t *testing.T, n *network) *channel.Endpoint {
	t.Helper()
	link := channel.New(16, deviceMTU, "")
	s, err := n.newStack(link)
	require.NoError(t, err)
	t.Cleanup(func() {
		s.Close()
		s.Wait()
	})
	return link
}

// packet returns an IPv4 packet that a program sends to dst.
func packet(dst netip.Addr, protocol tcpip.TransportProtocolNumber, payload []byte) *stack.PacketBuffer {
	ip := header.IPv4(make([]byte, header.IPv4MinimumSize))
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(header.IPv4MinimumSize + len(payload)),
		TTL:         64,
		Protocol:    uint8(protocol),
		SrcAddr:     tcpip.AddrFrom4(guest4.Addr().As4()),
		DstAddr:     tcpip.AddrFrom4(dst.As4()),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	return stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(append(ip, payload...))})
}

// tcpSYN returns a packet that opens a TCP connection to dst.
func tcpSYN(dst netip.AddrPort) *stack.PacketBuffer {
	tcp := header.TCP(make([]byte, header.TCPMinimumSize))
	tcp.Encode(&header.TCPFields{
		SrcPort: 40000, DstPort: dst.Port(), SeqNum: 1,
		DataOffset: header.TCPMinimumSize, Flags: header.TCPFlagSyn, WindowSize: 65535,
	})
	src, to := tcpip.AddrFrom4(guest4.Addr().As4()), tcpip.AddrFrom4(dst.Addr().As4())
	tcp.SetChecksum(^tcp.CalculateChecksum(header.PseudoHeaderChecksum(header.TCPProtocolNumber, src, to, header.TCPMinimumSize)))
	return packet(dst.Addr(), header.TCPProtocolNumber, tcp)
}

// TestNoICMP checks that no address answers a ping, and that a datagram to a
// port without a listener gets no ICMP error.
func TestNoICMP(t *testing.T) {
	link := testStack(t, &network{names: newNames(standIns, time.Now)})

	echo := header.ICMPv4(make([]byte, header.ICMPv4MinimumSize))
	echo.SetType(header.ICMPv4Echo)
	echo.SetChecksum(header.ICMPv4Checksum(echo, 0))
	link.InjectInbound(ipv4.ProtocolNumber, packet(netip.MustParseAddr("1.1.1.1"), header.ICMPv4ProtocolNumber, echo))

	udp := header.UDP(make([]byte, header.UDPMinimumSize))
	udp.Encode(&header.UDPFields{SrcPort: 40000, DstPort: 9, Length: header.UDPMinimumSize})
	link.InjectInbound(ipv4.ProtocolNumber, packet(netip.MustParseAddr("1.1.1.1"), header.UDPProtocolNumber, udp))

	// The stack answers an injected packet before InjectInbound returns.
	assert.Zero(t, link.NumQueued(), "the stack answered")
}

// TestRefusalBeforeReset checks that the commands hear of a refused
// connection before the program sees it reset, after which its command can
// end and hear nothing more.
func TestRefusalBeforeReset(t *testing.T) {
	var link *channel.Endpoint
	queued := make(chan int, 1)
	link = testStack(t, &network{
		dial:    answering(t, wire.Answer{Err: sandbox.ErrPrivateAddress}),
		refused: func(wire.Refused) { queued <- link.NumQueued() },
		names:   newNames(standIns, time.Now),
	})
	link.InjectInbound(ipv4.ProtocolNumber, tcpSYN(netip.MustParseAddrPort("10.1.2.3:80")))
	assert.Zero(t, <-queued, "the reset went out before the refusal was heard")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pkt := link.ReadContext(ctx)
	require.NotNil(t, pkt, "no reset")
	defer pkt.DecRef()
	view := pkt.ToView()
	defer view.Release()
	ip := header.IPv4(view.AsSlice())
	assert.True(t, header.TCP(ip.Payload()).Flags().Contains(header.TCPFlagRst))
}
