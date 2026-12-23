// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// answerTTL is the time in seconds for which a program may keep an answer.
const answerTTL = 60

// loopback is the address of localhost for each type of query that has one.
var loopback = map[dnsmessage.Type]netip.Addr{
	dnsmessage.TypeA:    netip.MustParseAddr("127.0.0.1"),
	dnsmessage.TypeAAAA: netip.IPv6Loopback(),
}

// answer returns the response to a DNS query, or nil for a message that gets
// none. A name has an IPv4 address that stands for it, whether it exists or
// not, and no IPv6 address, so that programs connect to the address that
// stands for it. Only localhost has addresses of its own: those of loopback.
func answer(query []byte, names *names) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response {
		return nil, nil
	}
	questions, err := p.AllQuestions()
	header := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired, RecursionAvailable: true}
	switch {
	case err != nil || len(questions) != 1:
		header.RCode = dnsmessage.RCodeFormatError
		return respond(header, nil, netip.Addr{})
	case h.OpCode != 0:
		header.RCode = dnsmessage.RCodeNotImplemented
		return respond(header, nil, netip.Addr{})
	}
	q := questions[0]
	name, err := sandbox.CanonicalHost(strings.TrimSuffix(q.Name.String(), "."))
	if err != nil {
		header.RCode = dnsmessage.RCodeNameError
		return respond(header, &q, netip.Addr{})
	}
	var addr netip.Addr
	switch {
	case q.Class != dnsmessage.ClassINET:
	case name == "localhost" || strings.HasSuffix(name, ".localhost"):
		addr = loopback[q.Type]
	case q.Type == dnsmessage.TypeA:
		if addr, err = names.addr(name); err != nil {
			header.RCode = dnsmessage.RCodeServerFailure
		}
	}
	return respond(header, &q, addr)
}

// respond builds a response with the question q, if any, and an answer of
// addr, if it is valid.
func respond(header dnsmessage.Header, q *dnsmessage.Question, addr netip.Addr) ([]byte, error) {
	b := dnsmessage.NewBuilder(nil, header)
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if q != nil {
		if err := b.Question(*q); err != nil {
			return nil, err
		}
	}
	if !addr.IsValid() {
		return b.Finish()
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	rh := dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: answerTTL}
	var err error
	if addr.Is4() {
		err = b.AResource(rh, dnsmessage.AResource{A: addr.As4()})
	} else {
		err = b.AAAAResource(rh, dnsmessage.AAAAResource{AAAA: addr.As16()})
	}
	if err != nil {
		return nil, err
	}
	return b.Finish()
}
