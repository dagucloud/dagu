// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StaleTurn returns the StartTurnRequest.Stale of a turn of dagRun, a
// DAG-run of the root DAG-run root: the one rule of every host that starts
// turns. An active turn of dagRun is stale: the steps of one DAG-run that
// share a conversation run its turns one at a time, in the one attempt of
// the DAG-run that runs, so that turn ended with the process that ran it.
// An active turn of another DAG-run is stale once liveness reports that its
// attempt no longer runs; with a nil liveness, it runs.
func StaleTurn(liveness AttemptLiveness, root, dagRun ir.DAGRunRef) func(context.Context, ActiveTurn) (bool, error) {
	return func(ctx context.Context, active ActiveTurn) (bool, error) {
		if active.DAGRun == dagRun {
			return true, nil
		}
		if liveness == nil {
			return false, nil
		}
		alive, err := liveness.AttemptAlive(ctx, root, active.DAGRun, active.AttemptID)
		return !alive, err
	}
}
