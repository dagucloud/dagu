// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package pathresume

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// WorkerWait is the error of a resume that no worker can take now. Nothing of
// the resume remains: every DAG-run waits as before, with the person's action
// stored.
type WorkerWait struct {
	// Needs are what the workers must offer that the resume goes to. It is
	// empty when a coordinator refused the resume although they were met.
	Needs []queue.WorkerNeed
	// Missing tells the worker that is not up.
	Missing *queue.NoWorkerError
	// Refusal is the coordinator's refusal, if it refused the resume.
	Refusal error

	root ir.DAGRunRef
	// runs are the DAG-runs that the resume would have continued.
	runs []*ir.DAGRunStatus
}

func (w *WorkerWait) Error() string {
	if w.Refusal != nil {
		return w.Refusal.Error()
	}
	return w.Missing.Error()
}

func (w *WorkerWait) Unwrap() error {
	if w.Refusal != nil {
		return w.Refusal
	}
	return w.Missing
}

// Conditions returns the conditions of a DAG-run that waits because of w.
func (w *WorkerWait) Conditions(checkedAt time.Time) []ir.DAGRunCondition {
	return w.Missing.Shortfall.Conditions(w.Missing.Selector, checkedAt)
}

// QueuedConditions returns the conditions under which the root DAG-run of dag
// and status is queued for its retry: that no worker can take it, or none when
// a worker can, when it needs none, and when that cannot be told now.
func (r Resumer) QueuedConditions(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) []ir.DAGRunCondition {
	anyWorker, err := r.goesToAnyWorker(ctx, dag, status, ir.RetryAgentOwnerWorkerID(status, "", false))
	if err != nil {
		return nil
	}
	wait, ok := errors.AsType[*WorkerWait](r.checkWorkers(ctx, &WorkerWait{}, dag, status, anyWorker, nil))
	if !ok {
		return nil
	}
	return wait.Conditions(time.Now())
}

// errRecorded ends the update of a DAG-run that already tells its wait.
var errRecorded = errors.New("the wait for a worker is recorded")

// Record records on each waiting DAG-run of the resume that it waits for a
// worker. A DAG-run that tells so already, or that no longer waits, stays as
// it is.
func (w *WorkerWait) Record(ctx context.Context, repository *persis.DAGRunRepository) error {
	conditions := w.Conditions(time.Now())
	var errs []error
	for _, run := range w.runs {
		if run.Status != ir.Waiting {
			continue
		}
		var options persis.DAGRunCompareAndSwapOptions
		if run.DAGRun() != w.root {
			options.RootDAGRun = w.root
		}
		_, _, err := repository.CompareAndSwapLatestAttemptStatus(ctx, run.DAGRun(), run.AttemptID, ir.Waiting,
			func(latest *ir.DAGRunStatus) error {
				if ir.SameDAGRunConditions(latest.Conditions, conditions) {
					return errRecorded
				}
				latest.Conditions = conditions
				return nil
			}, options)
		if err != nil && !errors.Is(err, errRecorded) {
			errs = append(errs, fmt.Errorf("record that DAG-run %s waits for a worker: %w", run.DAGRunID, err))
		}
	}
	return errors.Join(errs...)
}

// rolledBack returns the error of a resume whose launch failed with err and
// whose rollback returned rollbackErr. It is w when a coordinator refused the
// retry of dag, which goes to any worker when anyWorker is set, for a missing
// worker, and the rollback restored the DAG-runs.
func (w *WorkerWait) rolledBack(err, rollbackErr error, dag *ir.DAG, anyWorker bool) error {
	switch {
	case errors.Is(rollbackErr, queue.ErrRetryStaleLatest):
		return err
	case rollbackErr != nil:
		return errors.Join(err, rollbackErr)
	}
	shortfall := queue.RefusedShortfall(err)
	if !anyWorker || shortfall == queue.NoShortfall {
		return err
	}
	w.Needs, w.Refusal = nil, err
	w.Missing = &queue.NoWorkerError{Shortfall: shortfall, Selector: dag.WorkerSelector}
	return w
}

// goesToAnyWorker reports whether the retry of the DAG-run of dag and status
// goes to whichever worker dag selects. A DAG-run that only owner can
// continue does not.
func (r Resumer) goesToAnyWorker(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, owner string) (bool, error) {
	if r.AnyWorker == nil || owner != "" {
		return false, nil
	}
	return r.AnyWorker(ctx, dag, status)
}

// checkWorkers returns wait when no worker is up for the DAG-run of dag and
// status, which goes to a worker when anyWorker is set, or for one of the sub
// DAG-runs in path, the DAG-runs from the root down, that runs on a worker of
// its own.
func (r Resumer) checkWorkers(ctx context.Context, wait *WorkerWait, dag *ir.DAG, status *ir.DAGRunStatus, anyWorker bool, path []*ir.DAGRunStatus) error {
	if r.Workers == nil {
		return nil
	}
	if anyWorker {
		wait.Needs = append(wait.Needs, r.Workers.Need(dag, status))
	}
	for i := 1; i < len(path); i++ {
		run := path[i]
		if !dispatchedAlone(run, path[i-1]) || ir.RetryAgentOwnerWorkerID(run, "", false) != "" {
			continue
		}
		attempt, err := r.Repository.FindSubAttempt(ctx, wait.root, run.DAGRunID)
		if err != nil {
			return fmt.Errorf("find sub DAG-run %s: %w", run.DAGRunID, err)
		}
		// The snapshot holds the selector with which the caller's step last
		// sent the sub DAG-run to a worker.
		sub, err := attempt.ReadDAG(ctx)
		if err != nil {
			return fmt.Errorf("read the DAG of sub DAG-run %s: %w", run.DAGRunID, err)
		}
		wait.Needs = append(wait.Needs, r.Workers.Need(sub, run))
	}
	err := r.Workers.Check(ctx, wait.Needs...)
	if missing, ok := errors.AsType[*queue.NoWorkerError](err); ok {
		wait.Missing = missing
		return wait
	}
	return err
}

// dispatchedAlone reports whether run, called by caller, runs on a worker of
// its own. A sub DAG-run in its caller's process reports under the claim of
// its caller, and one on this host under none.
func dispatchedAlone(run, caller *ir.DAGRunStatus) bool {
	return run.ClaimKey != "" && run.ClaimKey != caller.ClaimKey
}
