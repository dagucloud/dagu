// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// withDAGDirHints adds to err, the error of the command of step as written in
// the DAG, what to write for each path that the command read in the folder of
// the run, where it is missing, while it is beside the DAG. A path counts only
// when err names it, so a step that failed for another reason gets no hint.
func withDAGDirHints(ctx context.Context, step ir.Step, err error) error {
	env := GetEnv(ctx)
	dagDir, _ := env.Scope.Get(runenv.EnvKeyDAGDir)
	text := err.Error()
	var hints []string
	for _, p := range spec.PathsBesideDAG(env.DAG, &step, dagDir, env.WorkingDir) {
		if strings.Contains(text, p.Path) {
			hints = append(hints, p.Hint())
		}
	}
	if len(hints) == 0 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, strings.Join(hints, "\n"))
}
