// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StaleTurn returns the StartTurnRequest.Stale of a turn of step in dagRun,
// the one rule of every host that starts turns. A turn that the same step
// of dagRun left active is stale: the step runs turns of its conversation
// one at a time, in the one attempt of its DAG-run that runs, so that turn
// ended with the process that ran it. Any other active turn runs.
func StaleTurn(dagRun ir.DAGRunRef, step string) func(context.Context, ActiveTurn) (bool, error) {
	return func(_ context.Context, active ActiveTurn) (bool, error) {
		return active.DAGRun == dagRun && active.Step == step, nil
	}
}
