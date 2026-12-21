// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// TurnAlive reports whether the attempt of an active turn still runs.
type TurnAlive func(ctx context.Context, active ActiveTurn) (bool, error)

// StaleTurn returns the StartTurnRequest.Stale of a turn of step in dagRun,
// the one rule of every host that starts turns. A turn that the same step
// of dagRun left active is stale: the step runs turns of its conversation
// one at a time, in the one attempt of its DAG-run that runs, so that turn
// ended with the process that ran it. Any other active turn is stale when
// alive reports that its attempt no longer runs; a nil alive treats it as
// running.
func StaleTurn(dagRun ir.DAGRunRef, step string, alive TurnAlive) func(context.Context, ActiveTurn) (bool, error) {
	return func(ctx context.Context, active ActiveTurn) (bool, error) {
		if active.DAGRun == dagRun && active.Step == step {
			return true, nil
		}
		if alive == nil {
			return false, nil
		}
		running, err := alive(ctx, active)
		return !running, err
	}
}
