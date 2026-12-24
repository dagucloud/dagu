// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
)

// resumesWaitingRun reports whether the run goes on from where it waited, as
// after an approval, a push-back, or a completed human task. A retry does not.
func (a *Agent) resumesWaitingRun() bool {
	target := a.retryTarget
	if target == nil {
		return false
	}
	return (target.Status == ir.Queued && target.Resume) ||
		(target.Status == ir.Waiting && a.retryPath.ContinuesRuns())
}

// overlayWorkspace writes the files of seed into dir and keeps the other files
// there, which the steps of an earlier attempt wrote.
func overlayWorkspace(seed *runtimeexec.WorkspaceSeed, dir string) error {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".workspace-*")
	if err != nil {
		return fmt.Errorf("create temporary workspace: %w", err)
	}
	defer func() { _ = fileutil.RemoveAll(tmp) }()

	source := filepath.Join(tmp, "files")
	if err := workspacebundle.Extract(seed.Archive, source, seed.Descriptor, workspacebundle.DefaultLimits()); err != nil {
		return err
	}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, rel)
		// Lstat, since a step may have left a link that leads out of dir.
		info, err := os.Lstat(target)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && (entry.IsDir() || info.IsDir()) {
			if entry.IsDir() && info.IsDir() {
				return nil
			}
			if err := fileutil.RemoveAll(target); err != nil {
				return err
			}
		}
		if err := fileutil.Rename(path, target); err != nil {
			return err
		}
		if entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
}
