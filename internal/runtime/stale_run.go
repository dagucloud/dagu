// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const staleLocalRunError = "process terminated unexpectedly - stale local process detected"

// RepairStaleLocalRun marks a running local run as failed after liveness checks
// have confirmed the local proc file is stale or missing. A stop that its
// process left unfinished ends it as aborted if it would be retried.
func RepairStaleLocalRun(
	ctx context.Context,
	attempt dagrun.Attempt,
	dag *ir.DAG,
) (*ir.DAGRunStatus, bool, error) {
	// Another repair of the run may be going on, or have ended. Without the lock
	// this one could undo it, and a later one can still repair the run.
	unlock, locked := persis.LockRun(ctx, attempt)
	defer unlock()
	if !locked {
		return nil, false, errors.New("the DAG-run is locked")
	}
	fullStatus, err := attempt.ReadStatusUncached(ctx)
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

	markActiveStatusFailed(repairedStatus, staleLocalRunError, time.Now())

	if err := parkAttempt(ctx, attempt, repairedStatus); err != nil {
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

func markActiveStatusFailed(status *ir.DAGRunStatus, reason string, finishedAt time.Time) {
	if status == nil {
		return
	}

	finishedAtFormatted := stringutil.FormatTime(finishedAt)
	status.Status = ir.Failed
	status.FinishedAt = finishedAtFormatted
	status.Error = reason

	status.Nodes = FailUnfinishedSteps(status.Nodes, reason, finishedAtFormatted)
}

// FailUnfinishedSteps returns nodes, the steps of a run that something else than the
// run itself ends, with none unfinished. The steps that ran or could start fail for
// reason, and a step on hold is aborted and keeps its hold. The steps after them end as
// after any failure, without having run, so a retry of the step before them runs them
// too. Nodes that change are replaced, since other readers may share them.
func FailUnfinishedSteps(nodes []*ir.Node, reason, finishedAt string) []*ir.Node {
	plan := planOfStored(nodes)
	graph := plan.runGraph(context.Background())
	ended := slices.Clone(nodes)
	var blocked []*ir.Node
	for i, node := range nodes {
		if node == nil || node.Status.IsDone() {
			continue
		}
		end, id := *node, plan.GetNodeByName(node.Step.Name).id
		ended[i] = &end
		switch state := graph.state[id]; {
		case state.held:
			end.Status = ir.NodeAborted
			graph.finish(id, outcomeAborted, nil)
		case state.started || state.ready:
			end.Status, end.Error, end.FinishedAt = ir.NodeFailed, reason, finishedAt
			graph.finish(id, outcomeFailed, nil)
		default:
			blocked = append(blocked, &end)
		}
	}
	for _, end := range blocked {
		node := plan.GetNodeByName(end.Step.Name)
		node.showBlocked(graph.state[node.id])
		state := node.State()
		end.Status, end.NotRoutedBy = state.Status, state.NotRoutedBy
		if state.Error != nil {
			end.Error = state.Error.Error()
		}
	}
	return ended
}

// planOfStored returns a plan of nodes, the stored steps of a run, with what tells
// which steps can start. A failure lets the run continue by its exit code or output only
// if the run has stored so. If the steps form no graph, each one stands alone.
func planOfStored(nodes []*ir.Node) *Plan {
	steps := make([]*Node, 0, len(nodes))
	for _, node := range nodes {
		if node == nil {
			continue
		}
		startedAt, _ := stringutil.ParseTime(node.StartedAt)
		steps = append(steps, NewNode(node.Step, NodeState{
			Status: node.Status, StartedAt: startedAt, Hold: node.Hold,
			ContinueOnMatched: node.ContinueOnMatched,
			SkippedByRetry:    node.SkippedByRetry, SkippedByNodeList: node.SkippedByNodeList, NotRoutedBy: node.NotRoutedBy,
		}))
	}
	plan, err := NewPlanFromNodes(steps...)
	if err != nil {
		for _, step := range steps {
			step.SetStep(ir.Step{Name: step.Name()})
		}
		plan, _ = NewPlanFromNodes(steps...)
	}
	return plan
}

func parkAttempt(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) error {
	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("open attempt: %w", err)
	}
	defer func() {
		if err := attempt.Close(ctx); err != nil {
			logger.Error(ctx, "Failed to close attempt", tag.Error(err))
		}
	}()

	if err := persis.ParkAttempt(ctx, attempt, status); err != nil {
		return fmt.Errorf("write status: %w", err)
	}

	return nil
}
