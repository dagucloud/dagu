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
	// followInterval is the wait of followLines for more output.
	followInterval = 50 * time.Millisecond
	// maxFollowedLine is the most bytes of a line that followLines keeps.
	maxFollowedLine = 1 << 20
	// maxInitWatchBytes bounds the part of the stream that serversUnreached
	// reads for the report of the MCP servers, which the CLI writes first.
	maxInitWatchBytes = 1 << 20
)

// followLines follows the file at path, the stdout of a running CLI, from its
// start, and calls read with each line, without its line end, until read
// returns false, or the file ends after exited is closed. It skips a line over
// maxFollowedLine, and read must not keep the line. It reads through a handle
// of its own, so it never moves the file position that the CLI writes at.
func followLines(path string, exited <-chan struct{}, read func(line []byte) bool) {
	spool, err := os.Open(path) //nolint:gosec // path is the stdout spool that the attempt created.
	if err != nil {
		return
	}
	defer func() { _ = spool.Close() }()
	tick := time.NewTicker(followInterval)
	defer tick.Stop()
	buf := make([]byte, 32<<10)
	var line []byte
	skipping, ending := false, false
	for {
		n, err := spool.Read(buf)
		for chunk := buf[:n]; len(chunk) > 0; {
			part, rest, ended := bytes.Cut(chunk, []byte("\n"))
			chunk = rest
			if skipping = skipping || len(line)+len(part) > maxFollowedLine; !skipping {
				line = append(line, part...)
			}
			if !ended {
				break
			}
			if !skipping && !read(line) {
				return
			}
			line, skipping = line[:0], false
		}
		if n > 0 && err == nil {
			continue
		}
		if ending {
			if len(line) > 0 && !skipping {
				read(line)
			}
			return
		}
		select {
		case <-exited:
			// The CLI can have written since the last read.
			ending = true
		case <-tick.C:
		}
	}
}

// serversUnreached follows the file at path, the stdout of the running CLI,
// and reports whether the first line that watch reads as a report of the MCP
// servers of the CLI does not give each of servers the status connected. It
// returns false once exited is closed, or after lines of maxInitWatchBytes with
// no such line.
func serversUnreached(path string, exited <-chan struct{}, servers []string, watch func(line []byte) (map[string]bool, bool)) bool {
	unreached, watched := false, 0
	followLines(path, exited, func(line []byte) bool {
		connected, ok := watch(line)
		unreached = ok && slices.ContainsFunc(servers, func(name string) bool { return !connected[name] })
		watched += len(line) + 1
		return !ok && watched < maxInitWatchBytes
	})
	return unreached
}
