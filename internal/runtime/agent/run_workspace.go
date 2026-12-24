// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
)

// keepsFiles reports whether the run goes on with the files that it waited
// with, which a person may have reviewed. A resume does, as after an approval,
// and so does a retry while a step of the run still waits.
func (a *Agent) keepsFiles() bool {
	target := a.retryTarget
	if target == nil {
		return false
	}
	return (target.Status == ir.Queued && target.Resume) ||
		slices.ContainsFunc(target.Nodes, func(node *ir.Node) bool {
			return node != nil && node.Status == ir.NodeWaiting
		})
}

// checkKeptFiles returns an error unless the run waited in its work directory
// and has files there. The source is no replacement for them, since it may
// have changed after a person reviewed the run.
func (a *Agent) checkKeptFiles() error {
	waited, waitedErr := os.Stat(a.retryTarget.WorkingDir)
	own, ownErr := os.Stat(a.workDir)
	files, readErr := os.ReadDir(a.workDir)
	if errors.Join(waitedErr, ownErr, readErr) == nil && os.SameFile(waited, own) && len(files) > 0 {
		return nil
	}
	return fmt.Errorf("the files that the run waited with are not in its work directory %s: start a new run", a.workDir)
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
		if err == nil {
			if entry.IsDir() && info.IsDir() {
				return nil
			}
			// Windows replaces no read-only file.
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
