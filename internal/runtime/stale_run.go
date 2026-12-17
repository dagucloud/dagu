// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const staleLocalRunError = "process terminated unexpectedly - stale local process detected"

// RepairStaleLocalRun marks a running local run as failed after liveness checks
// have confirmed the local proc file is stale or missing.
func RepairStaleLocalRun(
	ctx context.Context,
	attempt dagrun.Attempt,
	dag *ir.DAG,
) (*ir.DAGRunStatus, bool, error) {
	fullStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("read full status: %w", err)
	}
	// The run may have moved on since the liveness checks. A run that waits
	// for input or sits in a queue has no process by design, so it is not
	// stale.
	if fullStatus.Status != ir.Running {
		return fullStatus, false, nil
	}
	if fullStatus.WorkerID != "" && fullStatus.WorkerID != "local" {
		return fullStatus, false, nil
	}

	repairedStatus := cloneStatusForStaleRunRepair(fullStatus)
	if len(repairedStatus.Nodes) == 0 {
		if dag == nil {
			return nil, false, fmt.Errorf("dag is required when rebuilding missing nodes")
		}
		repairedStatus.Nodes = ir.NewNodesFromSteps(dag.Steps)
	}

	MarkActiveStatusFailed(repairedStatus, staleLocalRunError, time.Now())

	if err := writeAttemptStatus(ctx, attempt, *repairedStatus); err != nil {
		return nil, false, err
	}

	return repairedStatus, true, nil
}

func cloneStatusForStaleRunRepair(status *ir.DAGRunStatus) *ir.DAGRunStatus {
	if status == nil {
		return nil
	}

	cloned := *status
	if len(status.Nodes) > 0 {
		cloned.Nodes = make([]*ir.Node, 0, len(status.Nodes))
		for _, node := range status.Nodes {
			if node == nil {
				cloned.Nodes = append(cloned.Nodes, nil)
				continue
			}
			nodeCopy := *node
			cloned.Nodes = append(cloned.Nodes, &nodeCopy)
		}
	}

	return &cloned
}

// MarkActiveStatusFailed fails a stale run and its unfinished nodes in place,
// keeping unconsumed restorations resumable at the new stop time.
func MarkActiveStatusFailed(status *ir.DAGRunStatus, reason string, finishedAt time.Time) {
	if status == nil {
		return
	}

	finishedAtFormatted := stringutil.FormatTime(finishedAt)
	status.Status = ir.Failed
	status.Error = reason

	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		// A worker lost before its first report did not consume the saved
		// restoration. Match against the old finish time before advancing it.
		if status.RestorationPending && status.MatchesStepRestoration(node.Restoration) {
			checkpoint := status.RestorationCheckpoint()
			checkpoint.FinishedAt = finishedAtFormatted
			restoration := *node.Restoration
			restoration.Checkpoint = &checkpoint
			node.Restoration = &restoration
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
	status.FinishedAt = finishedAtFormatted
}

func writeAttemptStatus(ctx context.Context, attempt dagrun.Attempt, status ir.DAGRunStatus) error {
	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("open attempt: %w", err)
	}
	defer func() {
		if err := attempt.Close(ctx); err != nil {
			logger.Error(ctx, "Failed to close attempt", tag.Error(err))
		}
	}()

	if err := attempt.Write(ctx, status); err != nil {
		return fmt.Errorf("write status: %w", err)
	}

	return nil
}
