// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// Bounds of the wait for the root of a sub-run to finalize its status before
// a recovered resume admits it.
const (
	resumeSettleTimeout = 5 * time.Second
	resumeSettlePoll    = 50 * time.Millisecond
)

// settleResumeWatch settles the due watch of a person's action on runRef: it
// resumes the run when the action was stored and the process that stored it
// stopped before a resume took the run. It reports whether the watch can
// leave the queue. A watch that stays is settled again on a later pass.
func (d *queueDispatcher) settleResumeWatch(
	ctx context.Context,
	queueName string,
	runRef ir.DAGRunRef,
	itemID string,
	watch *queuedomain.ResumeWatch,
) bool {
	attempt, err := d.watchedAttempt(ctx, runRef, watch)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return true
	}
	if err != nil {
		logger.Error(ctx, "Failed to find the run of a resume watch", tag.Error(err))
		return false
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
		// A new attempt that wrote no status yet has claimed the run.
		return true
	}
	if err != nil {
		logger.Error(ctx, "Failed to read the run of a resume watch", tag.Error(err))
		return false
	}
	if !resumeOwed(status, watch) {
		return true
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to read the DAG of a resume watch", tag.Error(err), tag.DAG(runRef.Name))
		return false
	}
	logger.Info(ctx, "Resuming a run whose manual action was stored without a resume", tag.DAG(runRef.Name))
	var settled bool
	if watch.Root.Zero() {
		settled, err = true, d.enqueueOwedResume(ctx, dag, status)
	} else {
		settled, err = d.launchOwedSubRun(ctx, dag, status, queueName+"/"+itemID, watch)
	}
	if err != nil {
		logger.Error(ctx, "Failed to resume a run after its manual action", tag.Error(err), tag.DAG(runRef.Name))
		return errors.Is(err, queuedomain.ErrRetryStaleLatest)
	}
	return settled
}

func (d *queueDispatcher) watchedAttempt(ctx context.Context, runRef ir.DAGRunRef, watch *queuedomain.ResumeWatch) (dagrun.Attempt, error) {
	if watch.Root.Zero() {
		return d.dagRunRepository.FindAttempt(ctx, runRef)
	}
	return d.dagRunRepository.FindSubAttempt(ctx, watch.Root, runRef.ID)
}

// resumeOwed reports whether the action of watch is stored in status, the
// status of its run, and no attempt has taken it.
func resumeOwed(status *ir.DAGRunStatus, watch *queuedomain.ResumeWatch) bool {
	if status == nil || status.AttemptID != watch.AttemptID {
		return false
	}
	switch status.Status {
	case ir.Queued:
		return status.Resume
	case ir.Rejected:
		// Only the ancestors of a rejected sub-run go on.
		return !watch.Root.Zero()
	case ir.Waiting:
	default:
		return false
	}
	node, err := status.NodeByName(watch.Step)
	if err != nil || node.Status == ir.NodeWaiting {
		return false
	}
	if !watch.WhenReady {
		return true
	}
	if watch.Root.Zero() {
		return humantask.ApprovalResumeReady(status)
	}
	// A sub-run resumes only after every manual step is resolved.
	return !slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Status == ir.NodeWaiting })
}

// enqueueOwedResume queues the resume of a root run, which the queue then
// places as any other. It finishes a resume that was admitted but never
// queued or launched.
func (d *queueDispatcher) enqueueOwedResume(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) error {
	if status.Status == ir.Queued && status.ResumeAdmission == nil {
		name := status.ProcGroup
		if name == "" {
			name = dag.ProcGroup()
		}
		return d.queueStore.Enqueue(ctx, name, queuedomain.PriorityOf(status), status.DAGRun())
	}
	_, err := queuedomain.EnqueueRetry(ctx, d.dagRunRepository, d.queueStore, dag, status, queuedomain.EnqueueRetryOptions{
		Resume: true, Processes: runProcesses{d.procRepository},
	})
	return err
}

// launchOwedSubRun continues a sub-run, with the ancestors that wait on it
// when watch asks for them. No queue item carries a sub-run, so it launches
// the retry itself. It reports whether the watch can leave the queue: the
// coordinator holds a run it took, while a retry on this host removes the
// watch once it claims the run.
func (d *queueDispatcher) launchOwedSubRun(
	ctx context.Context,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	watchRef string,
	watch *queuedomain.ResumeWatch,
) (bool, error) {
	root, err := d.dagRunRepository.FindAttempt(ctx, watch.Root)
	if err != nil {
		return errors.Is(err, dagrun.ErrDAGRunIDNotFound), err
	}
	rootStatus, err := root.ReadStatusUncached(ctx)
	if err != nil {
		return false, err
	}
	if rootStatus.Status == ir.Running {
		// A resumed root runs its sub-runs itself. The watch stays until the
		// sub-run shows whether it took the action.
		return false, nil
	}

	processes := runProcesses{d.procRepository}
	launched := false
	launch := func(dag *ir.DAG, status *ir.DAGRunStatus, resume manualResume) error {
		resume.watch = watchRef
		if d.dagExecutor.distributedRun(ctx, dag, status) {
			launched = true
			return d.dagExecutor.executeResume(ctx, dag, status, resume)
		}
		ctx := context.WithoutCancel(ctx)
		go func() {
			if err := d.dagExecutor.executeResume(ctx, dag, status, resume); err != nil {
				logger.Error(ctx, "Failed to execute a resumed sub DAG run", tag.Error(err))
			}
		}()
		return nil
	}

	if watch.WhenReady {
		leaf := dagrun.RetryLeafResume
		if status.Status == ir.Rejected {
			leaf = dagrun.RetryLeafReuse
		}
		resumer := pathresume.Resumer{
			Repository: d.dagRunRepository,
			Processes:  processes,
			Settle: func(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
				return queuedomain.Settle(ctx, processes, attempt, status, resumeSettleTimeout, resumeSettlePoll)
			},
			Recover: true,
		}
		resumed, err := resumer.Resume(ctx, watch.Root, status.DAGRunID, watch.Step, leaf, func(_ context.Context, plan *pathresume.Plan) error {
			return launch(plan.RootDAG, plan.Status, manualResume{path: plan.Path, owner: plan.Owner})
		})
		if err != nil || resumed {
			return launched, err
		}
		if leaf == dagrun.RetryLeafReuse {
			return true, nil
		}
	}

	if status.Status != ir.Queued {
		admission, err := queuedomain.PrepareRetry(ctx, d.dagRunRepository, dag, status, queuedomain.EnqueueRetryOptions{
			Processes: processes, Resume: true, RootDAGRun: watch.Root,
		})
		if err != nil {
			return false, err
		}
		if admission == nil {
			return false, fmt.Errorf("sub DAG run %s was queued by another resume", status.DAGRunID)
		}
		status = admission.Status
	}
	err = launch(dag, status, manualResume{root: watch.Root})
	return launched, err
}

// runProcesses tells whether a process runs a run, whichever attempt it runs.
type runProcesses struct {
	processes interface {
		IsRunAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef) (bool, error)
	}
}

func (p runProcesses) IsAttemptAlive(ctx context.Context, group string, run ir.DAGRunRef, _ string) (bool, error) {
	return p.processes.IsRunAlive(ctx, group, run)
}

var _ queuedomain.RunProcesses = runProcesses{}
