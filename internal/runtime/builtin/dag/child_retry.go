// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

var _ runtime.ChildStepRetrier = (*parallelExecutor)(nil)

type childRetryRequest struct {
	retry runtime.ChildStepRetry
	reply chan childRetryReply
}

type childRetryReply struct {
	refusal string
	err     error
}

// RetryChildStep hands the retry to the loop of Run, which owns the children.
func (e *parallelExecutor) RetryChildStep(ctx context.Context, retry runtime.ChildStepRetry) (string, error) {
	req := childRetryRequest{retry: retry, reply: make(chan childRetryReply, 1)}
	select {
	case e.childRetries <- req:
		// The loop answers a request that it took at once.
		reply := <-req.reply
		return reply.refusal, reply.err
	case <-e.runDone:
		return dagrun.RefusedEnded, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// scheduleChildRetry returns the attempt that retries a step of an ended child
// which neither runs nor waits to run, or the reason of its refusal.
func (e *parallelExecutor) scheduleChildRetry(
	retry runtime.ChildStepRetry, pending []scheduledAttempt, busyRuns map[string]struct{},
) (attempt scheduledAttempt, refusal string, err error) {
	path := retry.RetryPath()
	runID := path.Hops[0].RunID
	if _, busy := busyRuns[runID]; busy {
		// The child has ended, but the loop has not seen its result yet.
		return scheduledAttempt{}, "", fmt.Errorf("child DAG-run %s is running", runID)
	}
	if slices.ContainsFunc(pending, func(a scheduledAttempt) bool { return a.runParams.RunID == runID && !a.reuse }) {
		return scheduledAttempt{}, dagrun.RefusedQueued, nil
	}
	for _, params := range e.runParamsList {
		if params.RunID == runID {
			return scheduledAttempt{
				runParams:  params,
				stepName:   path.NextStep(),
				retryPath:  path.Advance(),
				childRetry: &retry,
			}, "", nil
		}
	}
	return scheduledAttempt{}, "", errTargetRunMissing(runID, e.step.Name)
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
		res.notStarted = attempt.childRetry.Confirm(ctx) == nil
	}
	return res
}
