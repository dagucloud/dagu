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

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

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

// Resume continues the waiting root DAG-run root through the call steps that
// wait on its sub DAG-run subDAGRunID, and launches the retry with launch.
// leaf selects whether the sub DAG-run resumes from its checkpoint or reports
// its persisted result. stepName names any step of the sub DAG-run. It
// returns false, with nothing changed, when the root does not wait on the sub
// DAG-run that way, or left its waiting checkpoint before the retry claimed
// it: the caller then resumes the sub DAG-run alone.
func (r Resumer) Resume(
	ctx context.Context,
	root ir.DAGRunRef,
	subDAGRunID, stepName string,
	leaf dagrun.RetryLeaf,
	launch Launch,
) (bool, error) {
	resolved, subStatus, err := r.Repository.ResolveRetryPath(ctx, root, subDAGRunID, stepName)
	if errors.Is(err, dagrun.ErrInvalidRetryPath) || errors.Is(err, dagrun.ErrRepeatingStepTarget) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("resolve sub DAG-run path: %w", err)
	}
	path := dagrun.RetryPath{Hops: resolved.Hops, Leaf: leaf}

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
	waiting, err := r.waitsAlongPath(ctx, root, rootStatus, path)
	if err != nil || !waiting {
		return false, err
	}
	if humantask.ValidateRetry(rootStatus, path.RootStep()) != nil {
		return false, nil
	}
	rootDAG, err := rootAttempt.ReadDAG(ctx)
	if err != nil {
		return false, fmt.Errorf("read root DAG: %w", err)
	}

	plan := &Plan{RootDAG: rootDAG, Path: path}
	if leaf == dagrun.RetryLeafResume {
		plan.sub, err = r.admitSubRun(ctx, root, subStatus)
		if err != nil || plan.sub == nil {
			return false, err
		}
	}
	plan.root, err = queue.PrepareRetry(ctx, r.Repository, rootDAG, rootStatus, queue.EnqueueRetryOptions{
		Processes: r.Processes, Resume: true, TriggerActor: r.TriggerActor,
	})
	if err == nil && plan.root != nil {
		plan.Status = plan.root.Status
		// The admitted checkpoints drop the workers that ran them, which the
		// owner rule compares, so it reads the statuses before admission.
		var resumedSub *ir.DAGRunStatus
		if plan.sub != nil {
			resumedSub = subStatus
		}
		plan.Owner = ir.RetryPathAgentOwnerWorkerID(rootStatus, path.RootStep(), resumedSub, "", false)
		if err = launch(ctx, plan); err == nil {
			return true, nil
		}
	}
	if rollbackErr := plan.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, queue.ErrRetryStaleLatest) {
		return false, errors.Join(err, rollbackErr)
	}
	if err == nil || errors.Is(err, queue.ErrRetryStaleLatest) {
		// The root left its waiting checkpoint after it was read.
		return false, nil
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

// waitsAlongPath reports whether every run on path above its last child run
// waits, each through the call step that path names.
func (r Resumer) waitsAlongPath(ctx context.Context, root ir.DAGRunRef, rootStatus *ir.DAGRunStatus, path dagrun.RetryPath) (bool, error) {
	parent := rootStatus
	for i, hop := range path.Hops {
		if parent == nil || parent.Status != ir.Waiting {
			return false, nil
		}
		node, err := parent.NodeByName(hop.Step)
		if err != nil || node.Status != ir.NodeWaiting {
			return false, nil
		}
		if i == len(path.Hops)-1 {
			break
		}
		attempt, err := r.Repository.FindSubAttempt(ctx, root, hop.RunID)
		if err != nil {
			return false, fmt.Errorf("find sub DAG-run %s: %w", hop.RunID, err)
		}
		if parent, err = attempt.ReadStatus(ctx); err != nil {
			return false, fmt.Errorf("read sub DAG-run %s: %w", hop.RunID, err)
		}
	}
	return true, nil
}

// Settle waits until the attempt that recorded a waiting status has
// finalized it, and returns the status it finalized. A local attempt is
// finalized once its process has exited. It waits at most timeout, checking
// every poll.
func Settle(
	ctx context.Context,
	processes queue.RunProcesses,
	attempt dagrun.Attempt,
	status *ir.DAGRunStatus,
	timeout, poll time.Duration,
) (*ir.DAGRunStatus, error) {
	if status.Status != ir.Waiting || status.AttemptID == "" {
		return status, nil
	}
	deadline := time.Now().Add(timeout)
	pause := func() error {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("DAG-run attempt %s did not finish before the manual action timeout", status.AttemptID)
		}
		timer := time.NewTimer(poll)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	if !dispatch.IsRemoteWorkerID(status.WorkerID) {
		if processes == nil {
			return nil, errors.New("process store is unavailable")
		}
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return nil, fmt.Errorf("read DAG: %w", err)
		}
		for {
			alive, err := processes.IsAttemptAlive(ctx, dag.ProcGroup(), status.DAGRun(), status.AttemptID)
			if err != nil {
				return nil, fmt.Errorf("check attempt liveness: %w", err)
			}
			if !alive {
				break
			}
			if err := pause(); err != nil {
				return nil, err
			}
		}
	}
	for {
		latest, err := attempt.ReadStatus(ctx)
		if err != nil {
			return nil, fmt.Errorf("reload status: %w", err)
		}
		if latest.Status != ir.Waiting || latest.AttemptID != status.AttemptID || latest.FinishedAt != "" {
			return latest, nil
		}
		if err := pause(); err != nil {
			return nil, err
		}
	}
}
