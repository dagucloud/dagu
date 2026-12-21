// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
)

type liveRetryDecision struct {
	call    liveChildRetry
	attempt scheduledAttempt
	err     error
}

type liveChildRetry struct {
	ctx      context.Context
	delivery dagrun.LiveRetryDelivery
	reply    chan error
}

func (e *parallelExecutor) RetryLiveChild(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
	call := liveChildRetry{ctx, delivery, make(chan error, 1)}
	select {
	case e.liveRetries <- call:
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
		return ctx.Err()
	}
}

// Each busy child maps to the request that started its retry, or nil for an
// ordinary attempt. The worker's result need not carry an attempt ID.
type busyChildren map[string]*dagrun.LiveRetry

func (e *parallelExecutor) scheduleLiveChild(ctx context.Context, call liveChildRetry, pending []scheduledAttempt, busy busyChildren) (scheduledAttempt, error) {
	req := call.delivery.Request
	hop, ok := req.Path.Current()
	if e.nodes != nil || !ok || hop.Step != e.step.Name || e.cancelled() || ctx.Err() != nil || call.ctx.Err() != nil {
		return scheduledAttempt{}, fmt.Errorf("step %q cannot retry a child now", e.step.Name)
	}
	if _, running := busy[hop.RunID]; running {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s is running", hop.RunID)
	}
	for _, attempt := range pending {
		if attempt.runParams.RunID == hop.RunID {
			return scheduledAttempt{}, fmt.Errorf("child DAG-run %s already has an attempt pending", hop.RunID)
		}
	}
	e.lock.Lock()
	result := e.results[hop.RunID]
	_, missing := e.noResult[hop.RunID]
	e.lock.Unlock()
	if missing || result == nil || !dagrun.LiveRetryableRun(result.Status) {
		return scheduledAttempt{}, fmt.Errorf("child DAG-run %s has not finished", hop.RunID)
	}
	for _, params := range e.runParamsList {
		if params.RunID != hop.RunID {
			continue
		}
		path := req.Path.Advance()
		path.Live = true
		return scheduledAttempt{
			runParams: params,
			stepName:  req.Path.NextStep(),
			retryPath: path,
			liveRetry: &req,
		}, nil
	}
	return scheduledAttempt{}, errTargetRunMissing(hop.RunID, e.step.Name)
}
