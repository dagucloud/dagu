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
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
)

// keepsFiles reports whether the run goes on with the files that it waited
// with, which a person may have reviewed. A resume does, as after an approval,
// and so does a retry while the run or a step of it still waits.
func (a *Agent) keepsFiles() bool {
	target := a.retryTarget
	if target == nil {
		return false
	}
	return target.Status == ir.Waiting || (target.Status == ir.Queued && target.Resume) ||
		slices.ContainsFunc(target.Nodes, func(node *ir.Node) bool {
			return node != nil && node.Status == ir.NodeWaiting
		})
}

// checkKeptFiles returns an error when the run waited with files that are not
// in its work directory. waited is the directory that the run waited in, or nil
// when that is gone. The source is no replacement for the files, since it may
// have changed after a person reviewed the run.
func (a *Agent) checkKeptFiles(waited os.FileInfo) error {
	own, err := os.Stat(a.workDir)
	if err != nil {
		return fmt.Errorf("read DAG-run work directory: %w", err)
	}
	if waited != nil && os.SameFile(waited, own) {
		return nil
	}
	dir := a.retryTarget.WorkingDir
	// A child DAG without a declaration may have had the files of its parent,
	// in its work directory or in a temporary one.
	if !runtimeexec.HasDAGFileDependencies(a.dag) && filepath.Clean(dir) != filepath.Clean(a.workDir) &&
		!strings.HasPrefix(filepath.Base(filepath.Dir(dir)), "dagu-workspace-") {
		return nil
	}
	// An empty directory left here would pass the next time.
	_ = os.Remove(a.workDir)
	return fmt.Errorf("the files that the run waited with in %s are gone: start a new run", dir)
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
