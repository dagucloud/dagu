// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// DAGRunNotQueuedError reports that the latest visible attempt is no longer queued.
type DAGRunNotQueuedError struct {
	Status    ir.Status
	HasStatus bool
}

func (e *DAGRunNotQueuedError) Error() string {
	if e == nil || !e.HasStatus {
		return "dag-run is not queued"
	}
	return fmt.Sprintf("dag-run is not queued: %s", e.Status)
}

// AbortQueuedDAGRun takes a queued run off its way to execution. When a retry
// is queued on an attempt that ran, it only undoes the retry; see
// dequeueRetry. Otherwise it marks the latest visible queued attempt as aborted,
// hides it, and removes the dag-run record only when no visible attempts remain. A run
// that a restart policy queued stays visible instead, with a stop request, so
// the dequeue counts as an operator stop. A retry-disabled run stays visible
// too, without a stop request. Each of aborted runs once the attempt is
// aborted and before it is hidden, while the run can still be found, as the
// coordinator needs to drop its hold on a run that waits for a worker; an
// error from it ends the dequeue with the run aborted and visible.
func AbortQueuedDAGRun(ctx context.Context, dagRunRepository *persis.DAGRunRepository, dagRun ir.DAGRunRef, aborted ...func(context.Context) error) error {
	attempt, err := dagRunRepository.FindAttempt(ctx, dagRun)
	if err != nil {
		return err
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return err
	}
	if status == nil || status.Status != ir.Queued {
		return newDAGRunNotQueuedError(status)
	}

	if status.Retried != nil {
		return dequeueRetry(ctx, dagRunRepository, status)
	}

	finishedAt := stringutil.FormatTime(time.Now().UTC())
	currentStatus, swapped, err := dagRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx,
		dagRun,
		attempt.ID(),
		ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			latest.Status = ir.Aborted
			latest.FinishedAt = finishedAt
			latest.WorkerID = ""
			latest.PID = 0
			latest.PIDStartedAt = 0
			latest.LeaseAt = 0
			return nil
		}, persis.DAGRunCompareAndSwapOptions{},
	)
	if err != nil {
		return err
	}
	if !swapped {
		return newDAGRunNotQueuedError(currentStatus)
	}
	for _, fn := range aborted {
		if err := fn(ctx); err != nil {
			return err
		}
	}

	// The scheduler derives the next restart from the latest visible run, so
	// hiding this one would make it queue the same run again.
	if status.TriggerType == ir.TriggerTypeRestart {
		if err := attempt.Abort(ctx); err != nil {
			return fmt.Errorf("record stop request: %w", err)
		}
		return nil
	}

	// A retry-disabled run keeps its only attempt as a readable aborted run,
	// without a stop request.
	if status.RetryDisabled {
		return nil
	}

	if err := attempt.Hide(ctx); err != nil {
		logger.Warn(ctx, "Queued DAG-run was aborted but hiding the attempt failed",
			tag.DAG(dagRun.Name),
			tag.RunID(dagRun.ID),
			tag.AttemptID(attempt.ID()),
			tag.Error(err),
		)
		return fmt.Errorf("hide aborted attempt: %w", err)
	}

	_, err = dagRunRepository.FindAttempt(ctx, dagRun)
	if errors.Is(err, dagrun.ErrNoStatusData) {
		if err := dagRunRepository.RemoveDAGRun(ctx, dagRun, persis.DAGRunRemoveOptions{}); err != nil {
			return fmt.Errorf("remove empty dag-run record: %w", err)
		}
		return nil
	}
	if err != nil {
		return err
	}

	return nil
}

// dequeueRetry gives the attempt that a retry was queued on its outcome back,
// so the run keeps its history. Two outcomes would start the run again, so it
// ends aborted as a stop ends it: a failure that the scheduler is about to
// retry, and a waiting checkpoint that was about to resume. No worker holds
// the run, as the coordinator takes a retry only in a new attempt.
func dequeueRetry(ctx context.Context, dagRunRepository *persis.DAGRunRepository, queued *ir.DAGRunStatus) error {
	status, swapped, err := dagRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx,
		queued.DAGRun(),
		queued.AttemptID,
		ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			latest.RestoreRetriedOutcome()
			// In the same write, so the scheduler never sees the failure it
			// would retry.
			if dagrun.CanCancelFailedAutoRetryPendingRun(latest) {
				latest.Status = ir.Aborted
			}
			return nil
		}, persis.DAGRunCompareAndSwapOptions{Restored: true},
	)
	if err != nil {
		return err
	}
	if !swapped {
		return newDAGRunNotQueuedError(status)
	}
	if status.Status == ir.Waiting {
		return dagRunRepository.AbortWaitingRun(ctx, status, time.Now().UTC())
	}
	return nil
}

func newDAGRunNotQueuedError(status *ir.DAGRunStatus) *DAGRunNotQueuedError {
	if status == nil {
		return &DAGRunNotQueuedError{}
	}
	return &DAGRunNotQueuedError{
		Status:    status.Status,
		HasStatus: true,
	}
}
