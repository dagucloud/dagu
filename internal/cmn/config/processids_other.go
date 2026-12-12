// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package config

import (
	"fmt"
	"os"
	"runtime"
)

// CurrentProcessIDs returns the identity of this process. It fails when it
// cannot read the supplementary groups, so that no group of the process is
// missed; getuid and getgid cannot fail on these systems. Windows has no such
// IDs: os gives -1 for each, whose 32 bits lie outside every range, and no
// group.
func CurrentProcessIDs() (ProcessIDs, error) {
	groups, err := os.Getgroups()
	if err != nil && runtime.GOOS != "windows" {
		return ProcessIDs{}, fmt.Errorf("read the groups of the process: %w", err)
	}
	ids := ProcessIDs{EUID: idBits(os.Geteuid()), EGID: idBits(os.Getegid())}
	ids.UIDs = []uint32{idBits(os.Getuid()), ids.EUID}
	ids.GIDs = []uint32{idBits(os.Getgid()), ids.EGID}
	for _, id := range groups {
		ids.GIDs = append(ids.GIDs, idBits(id))
		ids.Groups = append(ids.Groups, idBits(id))
	}
	return ids, nil
}

// idBits returns the 32 bits of an ID that os gives as an int.
func idBits(id int) uint32 {
	return uint32(id) //nolint:gosec // keeps the 32 bits of the ID
}
