// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StaleTurn reports whether active, the active turn of a conversation of
// the root DAG-run root, ended with the process that ran it, as seen by a
// turn of dagRun that is about to start. A turn of dagRun is stale. A turn
// of another DAG-run is stale once liveness reports its attempt no longer
// running; with a nil liveness, it counts as running.
func StaleTurn(ctx context.Context, liveness AttemptLiveness, root, dagRun ir.DAGRunRef, active ActiveTurn) (bool, error) {
	// The steps of one DAG that share a conversation are ordered, and one
	// attempt of a DAG-run runs at a time.
	if active.DAGRun == dagRun {
		return true, nil
	}
	if liveness == nil {
		return false, nil
	}
	alive, err := liveness.AttemptAlive(ctx, root, active.DAGRun, active.AttemptID)
	return !alive, err
}
