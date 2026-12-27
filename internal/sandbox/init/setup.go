// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"slices"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// setupRoot holds a file for each setup that ran in the sandbox, named as
// the setup. It lies with the other files of the sandbox, so that a sandbox
// that comes back without what a setup wrote comes back without its record.
const setupRoot = "/.dagu/setup"

// setups lets one setup of the sandbox run at a time (Spec 117, "Setup"),
// in the order in which they came, and records the setups that ran.
type setups struct {
	dir string

	mu sync.Mutex
	// running is set while a setup holds the turn.
	running bool
	// waiting are the setups that wait for the turn, in the order in which
	// they came.
	waiting []*queued
}

// queued is a setup that waits for the turn.
type queued struct {
	name string
	// woken receives true when the setup gets the turn, or false when the
	// sandbox recorded its name meanwhile.
	woken chan bool
}

func newSetups(dir string) *setups {
	return &setups{dir: dir}
}

// messages are the messages that the host sends in a session.
type messages interface {
	Read() (wire.Message, error)
}

// await takes the turn of the setup name, whose session r and w carry, and
// returns the messages of the host that follow and the turn. It returns no
// turn when the setup does not run: the sandbox recorded the name, which
// init answered with SetupDone, or the session ended while the setup
// waited. A setup whose name the sandbox recorded waits for none.
func (s *setups) await(name string, r *wire.Reader, w *wire.Writer) (messages, *setupTurn) {
	s.mu.Lock()
	if s.ran(name) {
		s.mu.Unlock()
		_ = w.Write(wire.SetupDone{})
		return nil, nil
	}
	if !s.running {
		s.running = true
		s.mu.Unlock()
		return r, &setupTurn{setups: s, name: name}
	}
	q := &queued{name: name, woken: make(chan bool, 1)}
	s.waiting = append(s.waiting, q)
	s.mu.Unlock()
	return s.wait(q, r, w)
}

// wait tells the host that the setup of q waits, and waits until q gets
// the turn, its name is recorded, or the session ends. The host sends
// nothing until the command started, so a read that ends while the setup
// waits ends the session, and the first read after that is the first
// message for the command.
func (s *setups) wait(q *queued, r *wire.Reader, w *wire.Writer) (messages, *setupTurn) {
	if w.Write(wire.SetupWaits{}) != nil {
		s.leave(q)
		return nil, nil
	}
	next := make(chan read, 1)
	go func() {
		m, err := r.Read()
		next <- read{m, err}
	}()
	select {
	case took := <-q.woken:
		if !took {
			_ = w.Write(wire.SetupDone{})
			return nil, nil
		}
		return &waited{next: next, r: r}, &setupTurn{setups: s, name: q.name}
	case got := <-next:
		switch {
		case got.err == nil:
			log.Printf("session: %T while a setup waits", got.m)
		case errors.Is(got.err, wire.ErrProtocol):
			log.Printf("session: %v", got.err)
		}
		s.leave(q)
		return nil, nil
	}
}

// leave removes q, whose session ended, from the setups that wait, and
// passes the turn on if q got it meanwhile.
func (s *setups) leave(q *queued) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.waiting, q); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
		return
	}
	if <-q.woken {
		s.pass()
	}
}

// pass gives the turn to the setup that waited longest of those whose name
// the sandbox did not record, and ends the wait of the others: the sandbox
// ran them. s.mu is held.
func (s *setups) pass() {
	waiting := s.waiting
	s.running, s.waiting = false, nil
	for _, q := range waiting {
		switch {
		case s.ran(q.name):
			q.woken <- false
		case !s.running:
			s.running = true
			q.woken <- true
		default:
			s.waiting = append(s.waiting, q)
		}
	}
}

// ran reports whether the sandbox recorded the setup name.
func (s *setups) ran(name string) bool {
	_, err := os.Lstat(path.Join(s.dir, name))
	return err == nil
}

// record records that the setup name ran. It writes what the sandbox wrote
// to its disk first, so that no record outlives what the setup wrote when
// the sandbox ends without a save.
func (s *setups) record(name string) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := unix.Syncfs(int(dir.Fd())); err != nil { //nolint:gosec // a descriptor fits in an int.
		return fmt.Errorf("write the files of the sandbox to its disk: %w", err)
	}
	f, err := os.OpenFile(path.Join(s.dir, name), os.O_WRONLY|os.O_CREATE, 0o600) //nolint:gosec // a file in the folder of the records.
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return fileutil.SyncDir(s.dir)
}

// setupTurn is the turn of a setup that runs.
type setupTurn struct {
	setups *setups
	name   string
	ended  bool
}

// end records the setup if it succeeded, and passes the turn on. It returns
// why the record failed, after which the setup runs again. Only the first
// end of a turn does something.
func (t *setupTurn) end(succeeded bool) error {
	if t.ended {
		return nil
	}
	t.ended = true
	var err error
	if succeeded {
		err = t.setups.record(t.name)
	}
	t.setups.mu.Lock()
	defer t.setups.mu.Unlock()
	t.setups.pass()
	return err
}

// read is the outcome of a read of a message.
type read struct {
	m   wire.Message
	err error
}

// waited are the messages of a session whose first read began while its
// setup waited.
type waited struct {
	next <-chan read
	r    *wire.Reader
}

func (w *waited) Read() (wire.Message, error) {
	if w.next != nil {
		got := <-w.next
		w.next = nil
		return got.m, got.err
	}
	return w.r.Read()
}
