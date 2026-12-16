// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"os"
	"slices"
	"time"
)

const (
	// maxInitWatchBytes bounds the part of the stream that serversUnreached
	// reads for the report of the MCP servers, which the CLI writes first.
	maxInitWatchBytes = 1 << 20
	// initWatchInterval is the wait of serversUnreached for more output.
	initWatchInterval = 50 * time.Millisecond
)

// serversUnreached follows the file at path, the stdout of the running CLI,
// from its start, and reports whether the first line that watch reads as a
// report of the MCP servers of the CLI does not give each of servers the
// status connected. It returns false once exited is closed, or after
// maxInitWatchBytes with no such line, and keeps nothing but the line that
// it reads. It reads through a handle of its own, so it never moves the
// file position that the CLI writes at.
func serversUnreached(path string, exited <-chan struct{}, servers []string, watch func(line []byte) (map[string]bool, bool)) bool {
	spool, err := os.Open(path) //nolint:gosec // path is the stdout spool that the attempt created.
	if err != nil {
		return false
	}
	defer func() { _ = spool.Close() }()
	tick := time.NewTicker(initWatchInterval)
	defer tick.Stop()
	buf := make([]byte, 32<<10)
	var line []byte
	var offset int64
	for offset < maxInitWatchBytes {
		n, err := spool.ReadAt(buf[:min(int64(len(buf)), maxInitWatchBytes-offset)], offset)
		offset += int64(n)
		for chunk := buf[:n]; len(chunk) > 0; {
			end := bytes.IndexByte(chunk, '\n')
			if end < 0 {
				line = append(line, chunk...)
				break
			}
			line = append(line, chunk[:end]...)
			chunk = chunk[end+1:]
			if connected, ok := watch(line); ok {
				return slices.ContainsFunc(servers, func(name string) bool { return !connected[name] })
			}
			line = line[:0]
		}
		if n > 0 && err == nil {
			continue
		}
		select {
		case <-exited:
			return false
		case <-tick.C:
		}
	}
	return false
}
