// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"fmt"
	"os"
	"sync"
)

// maxLog bounds the size of the log of an owner, which starts anew with each
// owner. What runsc, the VM, and init print goes to the log, and the programs
// in the sandbox are not trusted to keep that small.
const maxLog = 1 << 20

// boundedLog writes to a file that is open for appending, and keeps it under
// a bound: once a write would take the file over it, the file starts anew
// with a line that says so, so that it holds the newest lines. Its methods
// can be called at the same time.
type boundedLog struct {
	mu    sync.Mutex
	file  *os.File
	bound int
	size  int
}

// startLog empties file, which is open for appending, and returns a log in
// it that stays under bound.
func startLog(file *os.File, bound int) (*boundedLog, error) {
	if err := file.Truncate(0); err != nil {
		return nil, err
	}
	return &boundedLog{file: file, bound: bound}, nil
}

// Write writes p to the file. Of a write that does not fit even in the file
// that started anew, the end is kept.
func (b *boundedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.size+len(p) > b.bound {
		if err := b.file.Truncate(0); err != nil {
			return 0, err
		}
		b.size = 0
		if err := b.write(fmt.Appendf(nil, "The log reached %d bytes, and started anew.\n", b.bound)); err != nil {
			return 0, err
		}
		if room := max(b.bound-b.size, 0); len(p) > room {
			p = p[len(p)-room:]
		}
	}
	if err := b.write(p); err != nil {
		return 0, err
	}
	return n, nil
}

func (b *boundedLog) write(p []byte) error {
	n, err := b.file.Write(p)
	b.size += n
	return err
}
