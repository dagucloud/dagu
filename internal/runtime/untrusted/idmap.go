// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// Files that state which IDs the user namespace of the process maps. An ID
// that a map leaves out cannot be a user ID or a group ID of a process in it.
const (
	uidMapFile = "/proc/self/uid_map"
	gidMapFile = "/proc/self/gid_map"
	// statusFile exists whenever /proc is mounted.
	statusFile = "/proc/self/status"
)

// idExtent is one line of an ID map: count IDs from first, as the process
// sees them.
type idExtent struct {
	first, count uint64
}

// checkIDMaps checks that the user namespace of the process maps every ID of
// the range of restricted users of cfg, both as a user ID and as a group ID.
// read reads a file. A kernel without user namespaces has no map files and
// maps every ID. A map that cannot be read or parsed fails the check, so that
// a range that the process cannot use never passes.
func checkIDMaps(read func(string) ([]byte, error), cfg config.SandboxConfig) error {
	if cfg.Size == 0 {
		return nil
	}
	first := uint64(cfg.UID)
	last := first + uint64(cfg.Size) - 1
	for _, idMap := range []struct{ kind, file string }{{"user", uidMapFile}, {"group", gidMapFile}} {
		content, err := read(idMap.file)
		if errors.Is(err, fs.ErrNotExist) && procMounted(read) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check the range of restricted user IDs %s: %w", cfg.UIDRange(), err)
		}
		extents, err := parseIDMap(string(content))
		if err != nil {
			return fmt.Errorf("check the range of restricted user IDs %s: %s: %w", cfg.UIDRange(), idMap.file, err)
		}
		if id, missing := firstUnmapped(extents, first, last); missing {
			return fmt.Errorf("the range of restricted user IDs %s holds %d, which the user namespace of the process does not map as a %s ID (%s)",
				cfg.UIDRange(), id, idMap.kind, idMap.file)
		}
	}
	return nil
}

// procMounted reports whether /proc of the process is mounted, so that a
// missing map file means a kernel without user namespaces.
func procMounted(read func(string) ([]byte, error)) bool {
	_, err := read(statusFile)
	return err == nil
}

// parseIDMap reads the content of an ID map: one line of three decimal
// numbers per extent, the first ID inside the namespace, the first ID outside
// it, and the count.
func parseIDMap(content string) ([]idExtent, error) {
	var extents []idExtent
	for line := range strings.Lines(content) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid line %q", strings.TrimSpace(line))
		}
		var numbers [3]uint64
		for i, field := range fields {
			n, err := strconv.ParseUint(field, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("invalid line %q", strings.TrimSpace(line))
			}
			numbers[i] = n
		}
		extents = append(extents, idExtent{first: numbers[0], count: numbers[2]})
	}
	return extents, nil
}

// firstUnmapped returns the first ID from first to last that no extent maps,
// and false when the extents map each of them.
func firstUnmapped(extents []idExtent, first, last uint64) (uint64, bool) {
	next := first
	for next <= last {
		advanced := false
		for _, e := range extents {
			if e.first <= next && next < e.first+e.count {
				next = e.first + e.count
				advanced = true
			}
		}
		if !advanced {
			return next, true
		}
	}
	return 0, false
}
