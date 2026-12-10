// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// launchRecordSuffix ends the name of a launch record in the runtime
	// folder.
	launchRecordSuffix = ".launch.json"
	launchRecordMode   = 0o600
)

// launchIDPattern is the form of a launch ID: 1 to 64 letters, digits, and
// hyphens.
var launchIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// LaunchRecord tells a host which process a launch of the desktop service
// started.
type LaunchRecord struct {
	LaunchID string `json:"launchId"`
	PID      int    `json:"pid"`
}

// CheckLaunchID returns an error unless id is a valid launch ID.
func CheckLaunchID(id string) error {
	if !launchIDPattern.MatchString(id) {
		return fmt.Errorf("launch ID %q must be 1 to 64 letters, digits, and hyphens", id)
	}
	return nil
}

// WriteLaunchRecord writes record as the launch record of the profile id,
// owner-only, and returns its path.
func (f *RuntimeFolder) WriteLaunchRecord(id ProfileID, record LaunchRecord) (string, error) {
	if err := CheckLaunchID(record.LaunchID); err != nil {
		return "", err
	}
	path := filepath.Join(f.path, id.Key()+"."+record.LaunchID+launchRecordSuffix)
	if err := fileutil.WriteJSONAtomic(path, record, launchRecordMode); err != nil {
		return "", fmt.Errorf("write the launch record: %w", err)
	}
	return path, nil
}

// RemoveLaunchRecord removes the launch record at path. A missing record is
// no error.
func RemoveLaunchRecord(path string) error {
	if err := fileutil.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
