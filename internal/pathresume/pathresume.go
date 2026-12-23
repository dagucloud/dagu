// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package pathresume resumes a waiting root DAG-run through the call steps
// that wait on one of its sub DAG-runs, so that every ancestor takes the sub
// DAG-run's outcome. The HTTP API and `dagu chat` resume through it, each
// with its own way to launch the retry.
package pathresume

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// ErrRootNotWaiting reports a root DAG-run that does not wait, or that left
// its waiting checkpoint before the retry claimed it.
var ErrRootNotWaiting = fmt.Errorf("root DAG-run is not waiting: %w", queue.ErrRetryStaleLatest)

// Resumer admits and launches resumes along retry paths.
type Resumer struct {
	Repository *persis.DAGRunRepository
	// Processes tells whether the execution that recorded a status still
	// owns its DAG-run.
	Processes queue.RunProcesses
	// Settle waits until the attempt that recorded status has finalized it,
	// and returns the status it finalized.
	Settle func(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error)
	// TriggerActor, when set, is the actor recorded on the resumed root.
	TriggerActor *string
	// Workers, when set, tells which workers are up. A sub DAG-run that runs
	// on a worker of its own then resumes only when one can take it.
	Workers *queue.Workers
}

// Plan is an admitted resume of a root DAG-run along a retry path.
type Plan struct {
	// RootDAG is the DAG of the root DAG-run.
	RootDAG *ir.DAG
	// Status is the admitted checkpoint of the root DAG-run.
	Status *ir.DAGRunStatus
	// Path leads from the root's call step to the sub DAG-run.
	Path dagrun.RetryPath
	// Owner is the worker that holds the agent sessions that the path
	// resumes, or "".
	Owner string

	root *queue.RetryAdmission
	sub  *queue.RetryAdmission
}

// Launch starts the retry that continues plan. It does not roll plan back.
type Launch func(ctx context.Context, plan *Plan) error

// Rollback restores the admitted checkpoints. It restores the sub DAG-run
// only after the root, since a root retry that claimed its run owns the sub
// DAG-run's checkpoint. It returns queue.ErrRetryStaleLatest when the retry
// claimed the root.
func (p *Plan) Rollback(ctx context.Context) error {
	if p.root != nil {
		if err := p.root.Rollback(ctx); err != nil {
			return err
		}
	}
	if p.sub == nil {
		return nil
	}
	return p.sub.Rollback(ctx)
}

// AwaitRoot returns the status of the DAG-run root, last read as rootStatus,
// once it no longer runs. A root starts to wait a moment after its sub DAG-run
// of subStatus does, so it gets timeout from then, and is read every poll. A
// root that still runs after that, as with another step, is returned as it is.
func AwaitRoot(
	ctx context.Context,
	repository *persis.DAGRunRepository,
	root ir.DAGRunRef,
	rootStatus, subStatus *ir.DAGRunStatus,
	timeout, poll time.Duration,
) (*ir.DAGRunStatus, error) {
	finishedAt, err := stringutil.ParseTime(subStatus.FinishedAt)
	if err != nil {
		return rootStatus, nil
	}
	deadline := finishedAt.Add(timeout)
	for rootStatus.Status == ir.Running && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
		attempt, err := repository.FindAttempt(ctx, root)
		if err != nil {
			return nil, err
		}
		if rootStatus, err = attempt.ReadStatus(ctx); err != nil {
			return nil, err
		}
	}
	return rootStatus, nil
}

// Resume continues the waiting root DAG-run root through the call steps that
// wait on its sub DAG-run subDAGRunID, and launches the retry with launch.
// leaf selects whether the sub DAG-run resumes from its checkpoint or reports
// its persisted result. stepName names any step of the sub DAG-run. It
// returns false, with nothing changed, when the root waits, but not on the
// sub DAG-run: the caller then resumes the sub DAG-run alone. It fails with
// ErrRootNotWaiting, with nothing changed, when the root does not wait, and
// with queue.ErrNoWorker, with nothing changed, when no worker can take a sub
// DAG-run that resumes on a worker of its own: the root would only run to wait
// again.
func (r Resumer) Resume(
	ctx context.Context,
	root ir.DAGRunRef,
	subDAGRunID, stepName string,
	leaf dagrun.RetryLeaf,
	launch Launch,
) (bool, error) {
	rootAttempt, err := r.Repository.FindAttempt(ctx, root)
	if err != nil {
		return false, fmt.Errorf("find root attempt: %w", err)
	}
	rootStatus, err := rootAttempt.ReadStatus(ctx)
	if err != nil {
		return false, fmt.Errorf("read root status: %w", err)
	}
	// The root's closing write would otherwise overwrite the admitted retry.
	rootStatus, err = r.Settle(ctx, rootAttempt, rootStatus)
	if err != nil {
		return false, fmt.Errorf("wait for root DAG-run to settle: %w", err)
	}
	// A root that runs may list no sub DAG-runs for a moment, as when a call
	// step starts again, so its path is resolved only once it waits.
	if rootStatus.Status != ir.Waiting {
		return false, ErrRootNotWaiting
	}
	resolved, subStatus, err := r.Repository.ResolveRetryPath(ctx, root, subDAGRunID, stepName)
	if errors.Is(err, dagrun.ErrInvalidRetryPath) || errors.Is(err, dagrun.ErrRepeatingStepTarget) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("resolve sub DAG-run path: %w", err)
	}
	path := dagrun.RetryPath{Hops: resolved.Hops, Leaf: leaf}
	resumed, err := r.waitingCallers(ctx, root, rootStatus, path)
	if err != nil || len(resumed) == 0 {
		return false, err
	}
	if leaf == dagrun.RetryLeafResume {
		resumed = append(resumed, subStatus)
	}
	if err := r.checkWorkers(ctx, root, resumed); err != nil {
		return false, err
	}
	rootDAG, err := rootAttempt.ReadDAG(ctx)
	if err != nil {
		return false, fmt.Errorf("read root DAG: %w", err)
	}

	// Two actions can reach the root through different sub DAG-runs. The root
	// is admitted first, so that the retry of the one that got it never reads
	// a sub DAG-run that the other left queued for a moment.
	plan := &Plan{RootDAG: rootDAG, Path: path}
	plan.root, err = queue.PrepareRetry(ctx, r.Repository, rootDAG, rootStatus, queue.EnqueueRetryOptions{
		Processes: r.Processes, Resume: true, TriggerActor: r.TriggerActor,
	})
	if errors.Is(err, queue.ErrRetryStaleLatest) || (err == nil && plan.root == nil) {
		return false, ErrRootNotWaiting
	}
	if err != nil {
		return false, err
	}
	plan.Status = plan.root.Status
	// The admitted checkpoints drop the workers that ran them, which the
	// owner rule compares, so it reads the statuses before admission.
	var resumedSub *ir.DAGRunStatus
	if leaf == dagrun.RetryLeafResume {
		resumedSub = subStatus
		plan.sub, err = r.admitSubRun(ctx, root, subStatus)
	}
	if err == nil && (resumedSub == nil || plan.sub != nil) {
		plan.Owner = ir.RetryPathAgentOwnerWorkerID(rootStatus, path.RootStep(), resumedSub, "", false)
		if err = launch(ctx, plan); err == nil {
			return true, nil
		}
	}
	if rollbackErr := plan.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, queue.ErrRetryStaleLatest) {
		return false, errors.Join(err, rollbackErr)
	}
	return false, err
}

// admitSubRun admits status as a resume checkpoint, so the sub DAG-run keeps
// its completed partial work when its caller continues it, as a direct
// resume of the sub DAG-run does.
func (r Resumer) admitSubRun(ctx context.Context, root ir.DAGRunRef, status *ir.DAGRunStatus) (*queue.RetryAdmission, error) {
	attempt, err := r.Repository.FindSubAttempt(ctx, root, status.DAGRunID)
	if err != nil {
		return nil, fmt.Errorf("find sub-attempt: %w", err)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, fmt.Errorf("read sub-DAG: %w", err)
	}
	return queue.PrepareRetry(ctx, r.Repository, dag, status, queue.EnqueueRetryOptions{
		Processes: r.Processes, Resume: true, RootDAGRun: root,
	})
}

// checkWorkers returns queue.ErrNoWorker when no worker can take one of the sub
// DAG-runs in path, the resumed DAG-runs from the root down, that runs on a
// worker of its own. Only one worker can continue a sub DAG-run with agent
// sessions, and its resume fails without that worker.
func (r Resumer) checkWorkers(ctx context.Context, root ir.DAGRunRef, path []*ir.DAGRunStatus) error {
	if r.Workers == nil {
		return nil
	}
	var dags []*ir.DAG
	for i := 1; i < len(path); i++ {
		run := path[i]
		if !dispatchedAlone(run, path[i-1]) || ir.RetryAgentOwnerWorkerID(run, "", false) != "" {
			continue
		}
		attempt, err := r.Repository.FindSubAttempt(ctx, root, run.DAGRunID)
		if err != nil {
			return fmt.Errorf("find sub DAG-run %s: %w", run.DAGRunID, err)
		}
		// The snapshot holds the selector with which the caller's step last
		// sent the sub DAG-run to a worker.
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return fmt.Errorf("read the DAG of sub DAG-run %s: %w", run.DAGRunID, err)
		}
		dags = append(dags, dag)
	}
	return r.Workers.Check(ctx, dags...)
}

// dispatchedAlone reports whether run, called by caller, runs on a worker of
// its own. A sub DAG-run in its caller's process reports under the claim of
// its caller, and one on this host under none.
func dispatchedAlone(run, caller *ir.DAGRunStatus) bool {
	return run.ClaimKey != "" && run.ClaimKey != caller.ClaimKey
}

// waitingCallers returns the statuses of the root and of every sub DAG-run on
// path above its last one, when each waits through the call step that path
// names. Otherwise it returns none.
func (r Resumer) waitingCallers(ctx context.Context, root ir.DAGRunRef, rootStatus *ir.DAGRunStatus, path dagrun.RetryPath) ([]*ir.DAGRunStatus, error) {
	caller := rootStatus
	var callers []*ir.DAGRunStatus
	for i, hop := range path.Hops {
		if caller == nil || caller.Status != ir.Waiting {
			return nil, nil
		}
		node, err := caller.NodeByName(hop.Step)
		if err != nil || node.Status != ir.NodeWaiting {
			return nil, nil
		}
		callers = append(callers, caller)
		if i == len(path.Hops)-1 {
			break
		}
		attempt, err := r.Repository.FindSubAttempt(ctx, root, hop.RunID)
		if err != nil {
			return nil, fmt.Errorf("find sub DAG-run %s: %w", hop.RunID, err)
		}
		if caller, err = attempt.ReadStatus(ctx); err != nil {
			return nil, fmt.Errorf("read sub DAG-run %s: %w", hop.RunID, err)
		}
	}
	return callers, nil
}
