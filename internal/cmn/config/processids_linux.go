// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
)

// CurrentProcessIDs returns the identity of this process, read from
// /proc/self/status. A failure to read or parse the file is an error, so
// that no ID of the process is missed.
func CurrentProcessIDs() (ProcessIDs, error) {
	const statusFile = "/proc/self/status"
	content, err := os.ReadFile(statusFile)
	if err != nil {
		return ProcessIDs{}, fmt.Errorf("read the IDs of the process: %w", err)
	}
	ids, err := parseStatusIDs(string(content))
	if err != nil {
		return ProcessIDs{}, fmt.Errorf("read the IDs of the process: %s: %w", statusFile, err)
	}
	return ids, nil
}
