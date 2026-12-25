// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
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

// RetryChildStep hands the command to the loop of Run, which owns the children.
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

// scheduleChildRetry returns the attempt that retry needs of a child which neither
// runs nor is about to, or the reason of its refusal. It returns neither when a
// change leaves the child waiting, or when the attempt is pending already.
func (e *parallelExecutor) scheduleChildRetry(
	ctx context.Context, retry runtime.ChildStepRetry, pending []scheduledAttempt, busyRuns map[string]struct{},
) (attempt *scheduledAttempt, refusal string, err error) {
	path := retry.RetryPath()
	runID := path.Hops[0].RunID
	if _, busy := busyRuns[runID]; busy {
		// The child has ended, but the loop has not seen its result yet.
		return nil, "", fmt.Errorf("child DAG-run %s is running", runID)
	}
	if i := slices.IndexFunc(pending, func(a scheduledAttempt) bool { return a.runParams.RunID == runID && !a.reuse }); i >= 0 {
		if queued := &pending[i]; queued.startsChildRetry() && queued.childRetry.ID == retry.ID {
			// The answer to the same command was not saved before, so the attempt
			// now waits for this one.
			queued.childRetry = &retry
			return nil, "", nil
		}
		return nil, dagrun.RefusedQueued, nil
	}
	i := slices.IndexFunc(e.runParamsList, func(params executor.RunParams) bool { return params.RunID == runID })
	if i < 0 {
		return nil, "", errTargetRunMissing(runID, e.step.Name)
	}
	if retry.Change != nil {
		if goesOn, refusal, err := retry.Change(ctx); !goesOn {
			return nil, refusal, err
		}
	}
	attempt = &scheduledAttempt{runParams: e.runParamsList[i], childRetry: &retry}
	attempt.follow(path)
	return attempt, "", nil
}

// follow makes the attempt enter its child run as path, which starts at the call,
// asks.
func (a *scheduledAttempt) follow(path dagrun.RetryPath) {
	a.runParams.ContinuesRun = path.ContinuesRuns()
	switch path.NextLeaf() {
	case dagrun.RetryLeafResume:
		// A plain attempt continues the existing child run from its checkpoint.
	case dagrun.RetryLeafReuse:
		a.reuse = true
	default:
		a.stepName = path.NextStep()
		a.retryPath = path.Advance()
	}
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
	if res.result == nil && attempt.startsChildRetry() && attempt.childRetry.Reruns() {
		res.notStarted = attempt.childRetry.Confirm(ctx) == nil
	}
	return res
}
