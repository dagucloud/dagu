// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// withDAGDirHints adds to err, the error of the command of step as written in
// the DAG, what to write for each path that the command read in the folder of
// the run, where it is missing, while it is beside the DAG. A path counts only
// when err names it whole, as the command writes it or below the folder of the
// run, so a step that failed for another reason gets no hint.
func withDAGDirHints(ctx context.Context, step ir.Step, err error) error {
	env := GetEnv(ctx)
	// The paths of a step that started in another folder start there, and a
	// DAG_DIR of the user's own does not lead to the folder of the DAG.
	dagDir, _ := env.Scope.Get(runenv.EnvKeyDAGDir)
	if env.WorkingDir != env.RunWorkDir || dagDir != env.DAGDir {
		return err
	}
	text := err.Error()
	// An error can name a path below the folder of the run, as Python does,
	// also with the links of the folder resolved.
	runDirs := []string{env.RunWorkDir}
	if resolved, evalErr := filepath.EvalSymlinks(env.RunWorkDir); evalErr == nil && resolved != env.RunWorkDir {
		runDirs = append(runDirs, resolved)
	}
	var hints []string
	// A run on a worker has no DAGDir, or has the copies of the files.
	for _, p := range spec.PathsBesideDAG(env.DAG, env.DAGDir, env.RunWorkDir, false)(&step, nil) {
		names := []string{regexp.QuoteMeta(p.Path)}
		for _, dir := range runDirs {
			// Python keeps the "./" of a path, and Node drops it.
			names = append(names, regexp.QuoteMeta(dir+"/"+p.Path), regexp.QuoteMeta(dir+"/"+path.Clean(p.Path)))
		}
		if regexp.MustCompile(`(^|[^\w./-])(` + strings.Join(names, "|") + `)($|[^\w./-])`).MatchString(text) {
			hints = append(hints, p.Hint())
		}
	}
	if len(hints) == 0 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, strings.Join(hints, "\n"))
}
