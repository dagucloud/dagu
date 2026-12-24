// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"fmt"
	"io"
	"sync"
)

// maxLog bounds what an owner writes to its log, which starts anew with each
// owner. What runsc, the VM, and init print goes to the log, and the programs
// in the sandbox are not trusted to keep that small.
const maxLog = 1 << 20

// boundedLog writes to w what is written to it, until the next write would
// take w over its bound. It then writes a line that says so, and drops the
// rest. Its methods can be called at the same time.
type boundedLog struct {
	mu    sync.Mutex
	w     io.Writer
	bound int
	left  int
	full  bool
	// midLine is true when the last write did not end a line.
	midLine bool
}

func newBoundedLog(w io.Writer, bound int) *boundedLog {
	return &boundedLog{w: w, bound: bound, left: bound}
}

// Write writes p to w, or drops it once the log is full. A dropped write
// succeeds, so that a program whose output reaches the log does not stall.
func (b *boundedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.full:
		return len(p), nil
	case len(p) <= b.left:
		b.left -= len(p)
		if len(p) > 0 {
			b.midLine = p[len(p)-1] != '\n'
		}
		return b.w.Write(p)
	}
	b.full = true
	notice := fmt.Sprintf("The log reached %d bytes, and drops what comes after until the owner ends.\n", b.bound)
	if b.midLine {
		notice = "\n" + notice
	}
	if _, err := io.WriteString(b.w, notice); err != nil {
		return 0, err
	}
	return len(p), nil
}
