// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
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
// a DAG of no file and no folder have none.
func (a *Agent) resolveDAGDir() string {
	if a.workDir != "" && (a.workspaceSeed != nil || runtimeexec.HasDAGFileDependencies(a.dag)) {
		return a.workDir
	}
	if dispatch.IsRemoteWorkerID(a.workerID) || a.dag.FilesDir() == "" {
		return ""
	}
	// A relative working_dir of a DAG file starts from this folder too.
	dir, err := filepath.Abs(a.dag.FilesDir())
	if err != nil {
		return ""
	}
	return dir
}

// dagFile returns the file in which the DAG was written. A backfill runs the
// text that it pinned, whose file only IdentityFile names.
func (a *Agent) dagFile() string {
	return cmp.Or(a.dag.SourceFile, a.dag.IdentityFile)
}

// checkDAGDir fails a run in which a step reads the DAG_DIR of Dagu when the
// run has no folder to give it, or when the step runs in a sandbox that cannot
// see that folder.
func (a *Agent) checkDAGDir(ctx context.Context) error {
	// A DAG_DIR of the run that Dagu did not give is the user's, from env,
	// params, dotenv, secrets or a runtime profile.
	value, _ := runtime.GetDAGContext(ctx).EnvScope.Get(runenv.EnvKeyDAGDir)
	steps := spec.StepsReadingDAGDir(a.dag, value != "" && value != a.dagDir)
	if len(steps) == 0 {
		return nil
	}
	switch {
	case a.dagDir != "":
	case dispatch.IsRemoteWorkerID(a.workerID):
		return errors.New("the DAG uses DAG_DIR, but a worker does not have the folder of the DAG.\n" + dagDirAdvice)
	default:
		return errors.New("the DAG uses DAG_DIR, but it has no file, so it has no folder.\n" +
			"Run it from a DAG file, or set the folder in env and use $DAG_DIR, such as: env: {DAG_DIR: /path/to/files}")
	}
	if a.dagDir != a.workDir && a.dagFile() != "" {
		if _, err := os.Stat(a.dagFile()); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the DAG uses DAG_DIR, but its file is no longer at %s.\n"+
				"Start a new run of the DAG from where it is now", a.dagFile())
		}
	}
	for _, step := range steps {
		if step.Sandboxed() && !a.sandboxSeesDAGDir(ctx, *step) {
			return fmt.Errorf("step %q uses DAG_DIR, but its sandbox does not have the folder of the DAG.\n%s",
				step.Name, dagDirAdvice)
		}
	}
	return nil
}

// sandboxSeesDAGDir reports whether a command of step in a sandbox sees the
// folder of the DAG: in the work directory of the run, or in the working
// directory of the step. A working directory that only a step can give, whose
// reference stays in the path, is not known before the run, and passes.
func (a *Agent) sandboxSeesDAGDir(ctx context.Context, step ir.Step) bool {
	if a.dagDir == a.workDir {
		return true
	}
	dir, err := runtime.StepWorkingDir(ctx, step)
	return err != nil || strings.Contains(dir, "$") || workspacebundle.IsPathWithin(dir, a.dagDir)
}
