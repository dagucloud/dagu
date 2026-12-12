// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
)

// currentProcessIDs returns the IDs of this process from /proc/self/status.
// A failure to read or parse the file is an error, so that an ID of the
// process is never missed.
func currentProcessIDs() (processIDs, error) {
	const statusFile = "/proc/self/status"
	content, err := os.ReadFile(statusFile)
	if err != nil {
		return processIDs{}, fmt.Errorf("read the IDs of the process: %w", err)
	}
	ids, err := parseStatusIDs(string(content))
	if err != nil {
		return processIDs{}, fmt.Errorf("read the IDs of the process: %s: %w", statusFile, err)
	}
	return ids, nil
}
