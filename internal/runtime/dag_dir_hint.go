// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// withDAGDirHints adds to err, the error of the command of step as written in
// the DAG, what to write for each path that the command read in the folder of
// the run, where it is missing, while it is beside the DAG. A path counts only
// when err names it whole, as the command writes it, so a step that failed
// for another reason gets no hint.
func withDAGDirHints(ctx context.Context, step ir.Step, err error) error {
	env := GetEnv(ctx)
	// The paths of a step that started in another folder start there, and a
	// DAG_DIR of the user's own does not lead to the folder of the DAG.
	dagDir, _ := env.Scope.Get(runenv.EnvKeyDAGDir)
	if env.WorkingDir != env.RunWorkDir || dagDir != env.DAGDir {
		return err
	}
	text := err.Error()
	var hints []string
	// A run on a worker has no DAGDir, or has the copies of the files.
	for _, p := range spec.PathsBesideDAG(env.DAG, env.DAGDir, env.RunWorkDir, false)(&step, nil) {
		if regexp.MustCompile(`(^|[^\w./-])` + regexp.QuoteMeta(p.Path) + `($|[^\w./-])`).MatchString(text) {
			hints = append(hints, p.Hint())
		}
	}
	if len(hints) == 0 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, strings.Join(hints, "\n"))
}
