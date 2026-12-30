// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// dagDirAdvice tells a DAG that names DAG_DIR how a run that cannot see the
// folder of the DAG still gets the files beside it.
const dagDirAdvice = "Name the files that the DAG needs, such as: dependencies: [scripts]"

// resolveDAGDir returns the folder of the files beside the DAG, for DAG_DIR:
// the work directory when it holds the copies of the dependencies, else the
// folder of the DAG file on the host of that file. A worker without copies and
// a DAG of no file have none.
func (a *Agent) resolveDAGDir() string {
	if a.workDir != "" && (a.workspaceSeed != nil || runtimeexec.HasDAGFileDependencies(a.dag)) {
		return a.workDir
	}
	if dispatch.IsRemoteWorkerID(a.workerID) || a.dag.SourceFile == "" {
		return ""
	}
	// A relative working_dir starts from this folder too.
	dir, err := filepath.Abs(filepath.Dir(a.dag.SourceFile))
	if err != nil {
		return ""
	}
	return dir
}

// checkDAGDir fails a run whose DAG names DAG_DIR when the run has no folder
// to give it, or when a sandboxed step cannot see that folder.
func (a *Agent) checkDAGDir(ctx context.Context) error {
	if !spec.ReferencesDAGDir(a.dag) {
		return nil
	}
	switch {
	case a.dagDir != "":
	case dispatch.IsRemoteWorkerID(a.workerID):
		return errors.New("the DAG uses DAG_DIR, but a worker does not have the folder of the DAG.\n" + dagDirAdvice)
	default:
		return errors.New("the DAG uses DAG_DIR, but it has no file, so it has no folder.\n" +
			"Run it from a DAG file, or set the folder in env, such as: env: {DAG_DIR: /path/to/files}")
	}
	if a.dagDir != a.workDir {
		if _, err := os.Stat(a.dag.SourceFile); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the DAG uses DAG_DIR, but its file is no longer at %s.\n"+
				"Start a new run of the DAG from where it is now", a.dag.SourceFile)
		}
	}
	var err error
	a.dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		if err == nil && step.Sandboxed() && !a.sandboxSeesDAGDir(ctx, *step) {
			err = fmt.Errorf("the DAG uses DAG_DIR, but the sandbox of step %q does not have the folder of the DAG.\n%s",
				step.Name, dagDirAdvice)
		}
	})
	return err
}

// sandboxSeesDAGDir reports whether a command of step in a sandbox sees the
// folder of the DAG: in the work directory of the run, or in the working
// directory of the step. A working directory that only a step can give is not
// known before the run, and passes.
func (a *Agent) sandboxSeesDAGDir(ctx context.Context, step ir.Step) bool {
	if a.dagDir == a.workDir {
		return true
	}
	dir, err := runtime.StepWorkingDir(ctx, step)
	return err != nil || workspacebundle.IsPathWithin(dir, a.dagDir)
}
