// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package skill

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// exchangeSkillDirs swaps the folders a and b in three renames, since Windows
// has no call that swaps them in one. Until the second rename, b does not
// exist. When that rename fails, b gets its folder back.
//
//	b ---1---> aside ---3---> a
//	a ---2---> b
func exchangeSkillDirs(a, b string) error {
	// The folder aside is beside b, not below a, whose parent the caller
	// deletes: it holds the only copy of b when b cannot get it back.
	parent, err := os.MkdirTemp(filepath.Dir(b), ".replaced-")
	if err != nil {
		return err
	}
	// Remove deletes an empty folder only, so an aside that stays is kept.
	defer func() { _ = fileutil.Remove(parent) }()
	aside := filepath.Join(parent, filepath.Base(b))
	if err := fileutil.Rename(b, aside); err != nil {
		// Windows moves no folder that holds an open file.
		if fileutil.IsTransientFileError(err) {
			return &ConflictError{Message: "another program has a file of the skill open"}
		}
		return err
	}
	if err := fileutil.Rename(a, b); err != nil {
		if restoreErr := fileutil.Rename(aside, b); restoreErr != nil {
			return &ConflictError{Message: fmt.Sprintf("the skill could not be replaced, and its folder is now %s: %v", aside, restoreErr)}
		}
		return err
	}
	// The swap is done for the readers of b. What cannot move to a is deleted
	// here, as the caller deletes a.
	if err := fileutil.Rename(aside, a); err != nil {
		_ = fileutil.RemoveAll(aside)
	}
	return nil
}
