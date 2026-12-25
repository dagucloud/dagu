// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"fmt"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// runsWithoutEventsFile names the record, in the data directory, that a
// process writes runs there without recording their run events.
const runsWithoutEventsFile = "runs-without-events"

// runsWithoutEventsNote is what the record says to whoever finds it.
const runsWithoutEventsNote = "An embedded Dagu engine writes runs in this data directory without run events.\n" +
	"While this file exists, live run lists read every run at each refetch.\n" +
	"Delete it once no embedded engine writes here.\n"

// MarkRunsWithoutEvents records in the data directory of cfg that this
// process writes runs there without recording their run events. The record
// stays until someone deletes it.
func MarkRunsWithoutEvents(cfg *config.Config) error {
	path := filepath.Join(cfg.Paths.DataDir, runsWithoutEventsFile)
	if fileutil.FileExists(path) {
		return nil
	}
	if err := fileutil.WriteFileAtomic(path, []byte(runsWithoutEventsNote), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// RunsWithoutEvents returns a function that reports whether a process
// recorded that it writes runs in the data directory of cfg without their
// run events.
func RunsWithoutEvents(cfg *config.Config) func() bool {
	path := filepath.Join(cfg.Paths.DataDir, runsWithoutEventsFile)
	return func() bool {
		return fileutil.FileExists(path)
	}
}
