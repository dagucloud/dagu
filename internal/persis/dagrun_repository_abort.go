// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// abortWaitingSubRuns ends the waiting sub-DAG-runs of a root that a stop ended
// while it waited, deepest first. They end after the root: a sub-DAG-run of a
// root that is no longer waiting cannot resume, so a failure to end one does
// not undo the stop. A sub-DAG-run that left its checkpoint meanwhile is left
// to the action that moved it.
func (r *DAGRunRepository) abortWaitingSubRuns(ctx context.Context, status *ir.DAGRunStatus) {
	abort := func(latest *ir.DAGRunStatus) error {
		dagrun.AbortWaiting(latest, status.FinishedAt)
		return nil
	}
	r.abortWaitingSubRunsOf(ctx, status.DAGRun(), status, abort, map[string]struct{}{}, false)
}

// abortReplacedSubRuns ends the waiting sub-DAG-runs that push-backs and retries
// of earlier steps replaced in the DAG-run of status, after a push-back. It only
// cleans up: a replaced sub-DAG-run that still waits is refused where its path is
// resolved. One that could not be ended before is tried again.
func (r *DAGRunRepository) abortReplacedSubRuns(ctx context.Context, status *ir.DAGRunStatus) {
	replaced := &ir.DAGRunStatus{}
	for _, node := range status.Nodes {
		if node != nil && node.ReplacedSubRuns != nil {
			replaced.Nodes = append(replaced.Nodes, &ir.Node{SubRuns: node.ReplacedSubRuns.SubRuns})
		}
	}
	finishedAt := stringutil.FormatTime(time.Now())
	abort := func(latest *ir.DAGRunStatus) error {
		dagrun.AbortWaiting(latest, finishedAt)
		return nil
	}
	r.abortWaitingSubRunsOf(ctx, cmp.Or(status.Root, status.DAGRun()), replaced, abort, map[string]struct{}{}, true)
}

// abortWaitingSubRunsOf ends the waiting sub-DAG-runs of parent. With all set, it
// also finds those below steps and sub-DAG-runs that do not wait, such as a failed
// parallel call of which one item waits.
func (r *DAGRunRepository) abortWaitingSubRunsOf(
	ctx context.Context,
	root ir.DAGRunRef,
	parent *ir.DAGRunStatus,
	abort func(*ir.DAGRunStatus) error,
	seen map[string]struct{},
	all bool,
) {
	for _, node := range parent.Nodes {
		// The root's waiting steps are already aborted when its sub-DAG-runs end.
		if node == nil || (!all && node.Status != ir.NodeWaiting && node.Status != ir.NodeAborted) {
			continue
		}
		for _, subRun := range slices.Concat(node.SubRuns, node.EarlierSubRuns()) {
			if _, ok := seen[subRun.DAGRunID]; ok || subRun.DAGRunID == "" {
				continue
			}
			seen[subRun.DAGRunID] = struct{}{}
			if err := r.abortWaitingSubRun(ctx, root, subRun.DAGRunID, abort, seen, all); err != nil {
				logger.Warn(ctx, "Failed to stop a waiting sub dag-run",
					tag.SubRunID(subRun.DAGRunID),
					tag.Error(err),
				)
			}
		}
	}
}

func (r *DAGRunRepository) abortWaitingSubRun(
	ctx context.Context,
	root ir.DAGRunRef,
	runID string,
	abort func(*ir.DAGRunStatus) error,
	seen map[string]struct{},
	all bool,
) error {
	attempt, err := r.FindSubAttempt(ctx, root, runID)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find sub dag-run: %w", err)
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("read sub dag-run: %w", err)
	}
	if status.Status == ir.Waiting || all {
		r.abortWaitingSubRunsOf(ctx, root, status, abort, seen, all)
	}
	if status.Status != ir.Waiting {
		return nil
	}
	if _, _, err := r.CompareAndSwapLatestAttemptStatus(
		ctx, status.DAGRun(), status.AttemptID, ir.Waiting, abort,
		DAGRunCompareAndSwapOptions{RootDAGRun: root},
	); err != nil {
		return fmt.Errorf("stop waiting sub dag-run: %w", err)
	}
	return nil
}
