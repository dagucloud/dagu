// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"container/list"
	"errors"
	"net/netip"
	"sync"
	"time"
)

// reuseAfter is how long an address that stands for a name stays unused
// before it can stand for another name. It is well above answerTTL, since
// programs keep an address longer than the answer allows.
const reuseAfter = 10 * time.Minute

var errNamesFull = errors.New("every address that stands for a name is in use")

// names gives each name that a program looks up an address of its own, which
// stands for the name when a program connects to it. The host resolves the
// name itself, so that it checks what it connects to.
type names struct {
	mu     sync.Mutex
	prefix netip.Prefix
	// next is the first address of prefix that never stood for a name.
	next   netip.Addr
	byName map[string]*standIn
	byAddr map[netip.Addr]*standIn
	// used orders the addresses by their last use, the oldest first.
	used list.List
	now  func() time.Time
}

type standIn struct {
	name string
	addr netip.Addr
	used time.Time
	elem *list.Element
}

// newNames returns the names whose addresses are those of prefix, but its
// first and its last.
func newNames(prefix netip.Prefix, now func() time.Time) *names {
	return &names{
		prefix: prefix,
		next:   prefix.Addr().Next(),
		byName: map[string]*standIn{},
		byAddr: map[netip.Addr]*standIn{},
		now:    now,
	}
}

// addr returns the address that stands for name.
func (n *names) addr(name string) (netip.Addr, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s, ok := n.byName[name]; ok {
		n.touch(s)
		return s.addr, nil
	}
	var s *standIn
	if last := n.next.Next(); n.prefix.Contains(last) {
		s = &standIn{addr: n.next}
		s.elem = n.used.PushBack(s)
		n.byAddr[s.addr] = s
		n.next = last
	} else {
		oldest := n.used.Front().Value.(*standIn)
		if n.now().Sub(oldest.used) < reuseAfter {
			return netip.Addr{}, errNamesFull
		}
		delete(n.byName, oldest.name)
		s = oldest
	}
	s.name = name
	n.byName[name] = s
	n.touch(s)
	return s.addr, nil
}

// name returns the name for which addr stands, if it stands for one.
func (n *names) name(addr netip.Addr) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s, ok := n.byAddr[addr]
	if !ok {
		return "", false
	}
	n.touch(s)
	return s.name, true
}

func (n *names) touch(s *standIn) {
	s.used = n.now()
	n.used.MoveToBack(s.elem)
}
