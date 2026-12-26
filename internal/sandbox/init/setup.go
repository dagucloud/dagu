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

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// setupRoot holds a file for each setup that ran in the sandbox, named as
// the setup. It lies with the other files of the sandbox, so that a sandbox
// that comes back without what a setup wrote comes back without its record.
const setupRoot = "/.dagu/setup"

// setups lets one setup of the sandbox run at a time (Spec 117, "Setup"),
// and records the setups that ran.
type setups struct {
	dir string
	// turn holds a value while a setup runs.
	turn chan struct{}
}

func newSetups(dir string) *setups {
	return &setups{dir: dir, turn: make(chan struct{}, 1)}
}

// messages are the messages that the host sends in a session.
type messages interface {
	Read() (wire.Message, error)
}

// await takes the turn of the setup name, whose session r and w carry, and
// returns the messages of the host that follow and the release of the
// turn. It returns no release when the setup does not run: the sandbox ran
// it before, which init answered with SetupDone, or the session ended while
// the setup waited.
func (s *setups) await(name string, r *wire.Reader, w *wire.Writer) (messages, func()) {
	// A setup that ran waits for no other.
	if s.ran(name) {
		_ = w.Write(wire.SetupDone{})
		return nil, nil
	}
	var in messages = r
	select {
	case s.turn <- struct{}{}:
	default:
		if in = s.wait(r, w); in == nil {
			return nil, nil
		}
	}
	release := func() { <-s.turn }
	// The setup that held the turn may have been this one.
	if s.ran(name) {
		release()
		_ = w.Write(wire.SetupDone{})
		return nil, nil
	}
	return in, release
}

// wait tells the host that the setup waits, and takes the turn once the
// setup that holds it ended. It returns the messages of the host that
// follow, or nil once the session ended meanwhile. The host sends nothing
// until the command started, so a read that ends while the setup waits ends
// the session, and the first read after that is the first message for the
// command.
func (s *setups) wait(r *wire.Reader, w *wire.Writer) messages {
	if w.Write(wire.SetupWaits{}) != nil {
		return nil
	}
	next := make(chan read, 1)
	go func() {
		m, err := r.Read()
		next <- read{m, err}
	}()
	select {
	case s.turn <- struct{}{}:
		return &waited{next: next, r: r}
	case got := <-next:
		switch {
		case got.err == nil:
			log.Printf("session: %T while a setup waits", got.m)
		case errors.Is(got.err, wire.ErrProtocol):
			log.Printf("session: %v", got.err)
		}
		return nil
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
	f, err := os.OpenFile(path.Join(s.dir, name), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return dir.Sync()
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
