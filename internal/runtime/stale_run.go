// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const staleLocalRunError = "process terminated unexpectedly - stale local process detected"

// RepairStaleLocalRun marks a running local run as failed after liveness checks
// have confirmed the local proc file is stale or missing.
func RepairStaleLocalRun(
	ctx context.Context,
	repository *persis.DAGRunRepository,
	checkpoint *ir.DAGRunStatus,
	dag *ir.DAG,
) (*ir.DAGRunStatus, bool, error) {
	if checkpoint.Status != ir.Running || !isLocalWorkerID(checkpoint.WorkerID) {
		return checkpoint, false, nil
	}

	// Another repair may have stopped the run and an operator restored it
	// since the liveness check. Mutate only the checked execution, under
	// the same lock as restoration, even when opening a fresh writer.
	var changed *ir.DAGRunStatus
	latest, swapped, err := repository.CompareAndSwapLatestAttemptStatus(
		ctx, checkpoint.DAGRun(), checkpoint.AttemptID, ir.Running,
		func(current *ir.DAGRunStatus) error {
			if !checkpoint.SameExecutionCheckpoint(current) || !isLocalWorkerID(current.WorkerID) ||
				current.PID != checkpoint.PID || current.PIDStartedAt != checkpoint.PIDStartedAt {
				changed = current
				return fmt.Errorf("running checkpoint changed during stale run repair")
			}
			if len(current.Nodes) == 0 {
				if dag == nil {
					return fmt.Errorf("dag is required when rebuilding missing nodes")
				}
				current.Nodes = ir.NewNodesFromSteps(dag.Steps)
			}
			markActiveStatusFailed(current, staleLocalRunError, time.Now())
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: checkpoint.Root, ExpectedAttemptKey: checkpoint.AttemptKey},
	)
	if changed != nil {
		return changed, false, nil
	}
	return latest, swapped, err
}

func markActiveStatusFailed(status *ir.DAGRunStatus, reason string, finishedAt time.Time) {
	if status == nil {
		return
	}

	finishedAtFormatted := stringutil.FormatTime(finishedAt)
	status.Status = ir.Failed
	status.FinishedAt = finishedAtFormatted
	status.Error = reason

	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		switch node.Status {
		case ir.NodeRunning, ir.NodeNotStarted, ir.NodeRetrying, ir.NodeWaiting:
			node.Status = ir.NodeFailed
			node.FinishedAt = finishedAtFormatted
			node.Error = reason
		case ir.NodeFailed, ir.NodeAborted, ir.NodeSucceeded, ir.NodeSkipped, ir.NodePartiallySucceeded, ir.NodeRejected:
			// Leave terminal nodes unchanged when failing the enclosing run.
		}
	}
}
