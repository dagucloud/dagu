// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// feeder writes the input of a command as the host sends it, and grants the
// host credit for each byte that it took. It holds what the command has not
// read yet, so that the messages behind the input, such as a signal, still
// arrive while the command does not read. A nil feeder is that of a command
// that gets no input, and grants the host no credit.
type feeder struct {
	f *os.File
	// owns reports whether the feeder closes f when the input ends.
	owns bool
	w    *wire.Writer

	mu    sync.Mutex
	ready *sync.Cond
	queue [][]byte
	// held counts the bytes that the host sent and init has not granted back.
	held int
	// closed reports whether the input ended, and stopped whether the
	// command did.
	closed, stopped bool
	closeFile       sync.Once
}

// newFeeder returns a feeder of f, a pipe that it owns or a terminal.
func newFeeder(f *os.File, owns bool, w *wire.Writer) *feeder {
	fd := &feeder{f: f, owns: owns, w: w}
	fd.ready = sync.NewCond(&fd.mu)
	go fd.run()
	return fd
}

// push queues input, and reports whether the host kept to its credit.
func (fd *feeder) push(p []byte) bool {
	if fd == nil {
		return false
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if fd.held+len(p) > wire.StdinWindow {
		return false
	}
	fd.queue = append(fd.queue, p)
	fd.held += len(p)
	fd.ready.Signal()
	return true
}

// close ends the input after what is queued.
func (fd *feeder) close() {
	if fd == nil {
		return
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	fd.closed = true
	fd.ready.Signal()
}

// stop drops what is queued, once the command ended.
func (fd *feeder) stop() {
	if fd == nil {
		return
	}
	fd.mu.Lock()
	fd.stopped = true
	fd.ready.Signal()
	fd.mu.Unlock()
	// The close ends a write that waits for a reader.
	fd.end()
}

func (fd *feeder) run() {
	failed := false
	for {
		fd.mu.Lock()
		for len(fd.queue) == 0 && !fd.closed && !fd.stopped {
			fd.ready.Wait()
		}
		if fd.stopped || len(fd.queue) == 0 {
			fd.mu.Unlock()
			break
		}
		chunk := fd.queue[0]
		fd.queue = fd.queue[1:]
		fd.mu.Unlock()
		// After a write fails, because the command closed its input, the
		// input goes nowhere, as in os/exec.
		if !failed {
			_, err := fd.f.Write(chunk)
			failed = err != nil
		}
		fd.mu.Lock()
		fd.held -= len(chunk)
		fd.mu.Unlock()
		_ = fd.w.Write(wire.StdinCredit{Bytes: len(chunk)})
	}
	fd.end()
}

func (fd *feeder) end() {
	if fd.owns {
		fd.closeFile.Do(func() { _ = fd.f.Close() })
	}
}
