// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"net"
	"strconv"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// maxNotes bounds the destinations that one command hears of (Spec 117,
// "Network").
const maxNotes = 100

// listeners are the commands that hear of the connections that the host
// refused while they run. Each hears of a destination once.
type listeners struct {
	mu  sync.Mutex
	set map[*listener]struct{}
}

// listener is a command that hears of refusals.
type listener struct {
	// notes receives each refusal that the command hears of. It holds every
	// note, so that a refusal never waits for a command.
	notes chan wire.Refused
	heard map[string]bool
}

func (l *listeners) add() *listener {
	x := &listener{notes: make(chan wire.Refused, maxNotes), heard: map[string]bool{}}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.set[x] = struct{}{}
	return x
}

// remove stops x from hearing, and closes its notes.
func (l *listeners) remove(x *listener) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.set, x)
	close(x.notes)
}

// refused tells each command of a refusal.
func (l *listeners) refused(r wire.Refused) {
	key := net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
	l.mu.Lock()
	defer l.mu.Unlock()
	for x := range l.set {
		if !x.heard[key] && len(x.heard) < maxNotes {
			x.heard[key] = true
			x.notes <- r
		}
	}
}
