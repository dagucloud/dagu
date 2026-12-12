// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package config

import (
	"fmt"
	"os"
	"runtime"
)

// currentProcessIDs returns the IDs of this process. It fails when it cannot
// read the supplementary groups, so that a group of the process is never
// missed; getuid and getgid cannot fail on these systems. Windows has no such
// IDs: os gives -1 for each, whose 32 bits lie outside every range, and no
// group.
func currentProcessIDs() (processIDs, error) {
	groups, err := os.Getgroups()
	if err != nil && runtime.GOOS != "windows" {
		return processIDs{}, fmt.Errorf("read the groups of the process: %w", err)
	}
	var ids processIDs
	for _, id := range []int{os.Getuid(), os.Geteuid()} {
		ids.uids = append(ids.uids, idBits(id))
	}
	for _, id := range append([]int{os.Getgid(), os.Getegid()}, groups...) {
		ids.gids = append(ids.gids, idBits(id))
	}
	return ids, nil
}

// idBits returns the 32 bits of an ID that os gives as an int.
func idBits(id int) uint32 {
	return uint32(id) //nolint:gosec // keeps the 32 bits of the ID
}
