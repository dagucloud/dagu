// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

var _ runtime.ChildStepRetrier = (*parallelExecutor)(nil)

type childRetryRequest struct {
	retry runtime.ChildStepRetry
	reply chan error
}

// RetryChildStep hands the retry to the loop of Run, which owns the children.
func (e *parallelExecutor) RetryChildStep(ctx context.Context, retry runtime.ChildStepRetry) error {
	req := childRetryRequest{retry: retry, reply: make(chan error, 1)}
	select {
	case e.childRetries <- req:
		// The loop answers a request that it took at once.
		return <-req.reply
	case <-e.runDone:
		return fmt.Errorf("step %q %w", e.step.Name, runtime.ErrParallelStepFinished)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetInitialChildRetry attaches the confirmed live child retry for a reopened
// finished parallel step so Run re-checks it at child dispatch.
func (e *parallelExecutor) SetInitialChildRetry(retry runtime.ChildStepRetry) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.initialChildRetry = &retry
}

// scheduleChildRetry returns the attempt that retries a step of a failed child
// which neither runs nor waits to run.
func (e *parallelExecutor) scheduleChildRetry(
	retry runtime.ChildStepRetry, pending []scheduledAttempt, busyRuns map[string]struct{},
) (scheduledAttempt, error) {
	runID := retry.SubRunID
	if _, busy := busyRuns[runID]; busy {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s is running", runID)
	}
	for _, attempt := range pending {
		if attempt.runParams.RunID == runID {
			return scheduledAttempt{}, fmt.Errorf("child DAG-run %s already has an attempt pending", runID)
		}
	}
	e.lock.Lock()
	result := e.results[runID]
	e.lock.Unlock()
	if result == nil || (result.Status != ir.Failed && result.Status != ir.PartiallySucceeded) {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s has no failed attempt", runID)
	}
	for _, params := range e.runParamsList {
		if params.RunID == runID {
			return scheduledAttempt{
				runParams:  params,
				stepName:   retry.StepName,
				retryPath:  dagrun.RetryPath{Step: retry.StepName, LocalOnly: true},
				childRetry: &retry,
			}, nil
		}
	}
	return scheduledAttempt{}, errTargetRunMissing(runID, e.step.Name)
}

// startsChildRetry reports whether the attempt is the one an operator asked
// for, not an automatic retry within it.
func (a scheduledAttempt) startsChildRetry() bool {
	return a.childRetry != nil && a.readyAt.IsZero()
}

// runScheduled runs one attempt. A child retry that records no new attempt of
// the child is marked, since the earlier failure is then still the result.
func (e *parallelExecutor) runScheduled(ctx context.Context, attempt scheduledAttempt) attemptResult {
	res := attemptResult{attempt: attempt}
	if attempt.startsChildRetry() {
		if err := attempt.childRetry.Confirm(ctx); err != nil {
			res.err, res.notStarted = err, true
			return res
		}
	}
	res.result, res.err = e.runAttempt(ctx, &res.attempt)
	if res.result == nil && attempt.startsChildRetry() {
		if attempt.childRetry.Confirm(ctx) == nil {
			res.notStarted = true
			res.reuseOriginal = true
		}
	}
	return res
}
