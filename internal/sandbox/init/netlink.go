// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// rtnetlink configures the interfaces and routes of the sandbox's kernel. It
// sends only the attributes that both Linux and gVisor take.
type rtnetlink struct {
	fd  int
	seq uint32
}

func openRtnetlink() (*rtnetlink, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &rtnetlink{fd: fd}, nil
}

func (nl *rtnetlink) close() { _ = unix.Close(nl.fd) }

// linkUp brings the interface of index up, with mtu if it is not zero.
func (nl *rtnetlink) linkUp(index int, mtu uint32) error {
	msg := unix.IfInfomsg{Family: unix.AF_UNSPEC, Index: int32(index), Flags: unix.IFF_UP, Change: unix.IFF_UP} //nolint:gosec // an index of an interface.
	body := structBytes(&msg)
	if mtu != 0 {
		body = appendAttr(body, unix.IFLA_MTU, binary.NativeEndian.AppendUint32(nil, mtu))
	}
	return nl.request(unix.RTM_NEWLINK, 0, body)
}

// addAddr gives the interface of index the address and the length of its
// prefix.
func (nl *rtnetlink) addAddr(index int, prefix netip.Prefix) error {
	msg := unix.IfAddrmsg{Family: family(prefix.Addr()), Prefixlen: uint8(prefix.Bits()), Index: uint32(index)} //nolint:gosec // a prefix length and an index of an interface.
	body := structBytes(&msg)
	addr := prefix.Addr().AsSlice()
	body = appendAttr(body, unix.IFA_LOCAL, addr)
	body = appendAttr(body, unix.IFA_ADDRESS, addr)
	return nl.request(unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_EXCL, body)
}

// addDefaultRoute routes every address of the family of zero, an
// unspecified address, to the interface of index.
func (nl *rtnetlink) addDefaultRoute(index int, zero netip.Addr) error {
	msg := unix.RtMsg{
		Family:   family(zero),
		Table:    unix.RT_TABLE_MAIN,
		Protocol: unix.RTPROT_BOOT,
		Scope:    unix.RT_SCOPE_LINK,
		Type:     unix.RTN_UNICAST,
	}
	body := structBytes(&msg)
	// gVisor takes a route without a gateway only with a destination.
	body = appendAttr(body, unix.RTA_DST, zero.AsSlice())
	body = appendAttr(body, unix.RTA_OIF, binary.NativeEndian.AppendUint32(nil, uint32(index))) //nolint:gosec // an index of an interface.
	return nl.request(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_EXCL, body)
}

func family(addr netip.Addr) uint8 {
	if addr.Is4() {
		return unix.AF_INET
	}
	return unix.AF_INET6
}

// request sends a message and waits for its acknowledgement.
func (nl *rtnetlink) request(typ uint16, flags uint16, body []byte) error {
	nl.seq++
	header := unix.NlMsghdr{
		Len:   uint32(unix.SizeofNlMsghdr + len(body)), //nolint:gosec // a message of a few dozen bytes.
		Type:  typ,
		Flags: unix.NLM_F_REQUEST | unix.NLM_F_ACK | flags,
		Seq:   nl.seq,
	}
	msg := append(structBytes(&header), body...)
	if err := unix.Sendto(nl.fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, unix.Getpagesize())
	for {
		n, _, err := unix.Recvfrom(nl.fd, buf, 0)
		if err != nil {
			return err
		}
		replies, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, reply := range replies {
			if reply.Header.Seq != nl.seq || reply.Header.Type != unix.NLMSG_ERROR {
				continue
			}
			if len(reply.Data) < 4 {
				return errors.New("a short netlink acknowledgement")
			}
			// The kernel acknowledges with zero or a negated errno.
			if errno := -binary.NativeEndian.Uint32(reply.Data); errno != 0 {
				return unix.Errno(errno)
			}
			return nil
		}
	}
}

// appendAttr appends a route attribute, padded to four bytes.
func appendAttr(b []byte, typ uint16, value []byte) []byte {
	length := unix.SizeofRtAttr + len(value)
	b = binary.NativeEndian.AppendUint16(b, uint16(length)) //nolint:gosec // an attribute of a few bytes.
	b = binary.NativeEndian.AppendUint16(b, typ)
	b = append(b, value...)
	for range rtaAlign(length) - length {
		b = append(b, 0)
	}
	return b
}

func rtaAlign(n int) int { return (n + unix.RTA_ALIGNTO - 1) &^ (unix.RTA_ALIGNTO - 1) }

// structBytes returns the bytes of a fixed-size message header in the byte
// order of the kernel.
func structBytes[T any](v *T) []byte {
	return append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(v)), unsafe.Sizeof(*v))...) //nolint:gosec // a header of x/sys, laid out as the kernel's.
}
