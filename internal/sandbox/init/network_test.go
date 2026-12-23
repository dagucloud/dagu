// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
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
