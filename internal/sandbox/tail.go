// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "sync"

// Tail keeps the last bytes written to it, for an error to quote what a
// program printed. Its methods can be called at the same time.
type Tail struct {
	mu   sync.Mutex
	size int
	buf  []byte
}

// NewTail returns a Tail that keeps the last size bytes.
func NewTail(size int) *Tail {
	return &Tail{size: size}
}

func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.size; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *Tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
