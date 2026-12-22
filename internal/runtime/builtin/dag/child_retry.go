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

type childRetryDecision struct {
	call    childRetryRequest
	attempt scheduledAttempt
	err     error
}

type childRetryRequest struct {
	ctx      context.Context
	delivery runtime.ChildStepRetry
	reply    chan error
}

func (e *parallelExecutor) RetryChildStep(ctx context.Context, delivery runtime.ChildStepRetry) error {
	call := childRetryRequest{ctx, delivery, make(chan error, 1)}
	select {
	case e.childRetries <- call:
	case <-e.runDone:
		return fmt.Errorf("step %q finished while the retry was being picked up", e.step.Name)
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-call.reply:
		return err
	case <-e.runDone:
		// A fast child can finish before the caller reads the queue decision.
		select {
		case err := <-call.reply:
			return err
		default:
			return fmt.Errorf("step %q finished while the retry was being picked up", e.step.Name)
		}
	case <-ctx.Done():
		// The owner can already have committed even if its reply is delayed.
		select {
		case err := <-call.reply:
			return err
		default:
			return runtime.ErrRetryUnconfirmed
		}
	}
}

type busyChildren map[string]*runtime.ChildStepRetry

func (e *parallelExecutor) scheduleChildRetry(ctx context.Context, call childRetryRequest, pending []scheduledAttempt, busy busyChildren) (scheduledAttempt, error) {
	req := call.delivery
	if e.nodes != nil || req.ParentStep != e.step.Name || e.cancelled() || ctx.Err() != nil || call.ctx.Err() != nil {
		return scheduledAttempt{}, fmt.Errorf("step %q cannot retry a child now", e.step.Name)
	}
	if _, running := busy[req.SubRunID]; running {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s is running", req.SubRunID)
	}
	for _, attempt := range pending {
		if attempt.runParams.RunID == req.SubRunID {
			return scheduledAttempt{}, fmt.Errorf("child DAG-run %s already has an attempt pending", req.SubRunID)
		}
	}
	e.lock.Lock()
	result := e.results[req.SubRunID]
	_, missing := e.noResult[req.SubRunID]
	e.lock.Unlock()
	if missing || result == nil || (result.Status != ir.Failed && result.Status != ir.PartiallySucceeded) {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s has no matching failed attempt", req.SubRunID)
	}
	for _, params := range e.runParamsList {
		if params.RunID == req.SubRunID {
			return scheduledAttempt{
				runParams:  params,
				stepName:   req.StepName,
				retryPath:  dagrun.RetryPath{Step: req.StepName, PreserveFailures: true},
				childRetry: &req,
			}, nil
		}
	}
	return scheduledAttempt{}, errTargetRunMissing(req.SubRunID, e.step.Name)
}
