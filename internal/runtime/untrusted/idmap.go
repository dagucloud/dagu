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

// procSelf is /proc/self of the process.
const procSelf = "/proc/self"

// Files of procSelf that state which IDs the user namespace of the process
// maps. An ID that a map leaves out cannot be a user ID or a group ID of a
// process in it.
const (
	uidMapFile = "uid_map"
	gidMapFile = "gid_map"
)

// idExtent is one line of an ID map: count IDs from first, as the process
// sees them.
type idExtent struct {
	first, count uint64
}

// checkIDMaps checks that the user namespace of the process maps every ID of
// the range of restricted users, both as a user ID and as a group ID. proc
// is procSelf. A kernel without user namespaces has neither the map files
// nor ns/user, and maps every ID. A map that cannot be read or parsed fails
// the check, so that a range that the process cannot use never passes.
func checkIDMaps(proc fs.FS, ids config.SandboxRange) error {
	if ids.Size == 0 {
		return errors.New("the range of restricted user IDs is empty")
	}
	first := uint64(ids.First)
	last := first + uint64(ids.Size) - 1
	for _, idMap := range []struct{ kind, file string }{{"user", uidMapFile}, {"group", gidMapFile}} {
		path := procSelf + "/" + idMap.file
		content, err := fs.ReadFile(proc, idMap.file)
		if errors.Is(err, fs.ErrNotExist) && withoutUserNamespaces(proc) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check the range of restricted user IDs %s: read %s: %w", ids, path, err)
		}
		extents, err := parseIDMap(string(content))
		if err != nil {
			return fmt.Errorf("check the range of restricted user IDs %s: %s: %w", ids, path, err)
		}
		if id, missing := firstUnmapped(extents, first, last); missing {
			return fmt.Errorf("the range of restricted user IDs %s holds %d, which the user namespace of the process does not map as a %s ID (%s)",
				ids, id, idMap.kind, path)
		}
	}
	return nil
}

// withoutUserNamespaces reports a kernel without user namespaces: proc is
// mounted, since it has status, and has no ns/user. A missing /proc reports
// false.
func withoutUserNamespaces(proc fs.FS) bool {
	if _, err := fs.Stat(proc, "status"); err != nil {
		return false
	}
	_, err := fs.Stat(proc, "ns/user")
	return errors.Is(err, fs.ErrNotExist)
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
