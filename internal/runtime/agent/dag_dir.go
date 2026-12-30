// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/dispatch"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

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
