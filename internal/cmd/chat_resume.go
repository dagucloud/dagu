// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/queue"
	runtimeenvtransport "github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// Bounds of the wait for a root DAG-run to finalize its status before a
// resume along a retry path admits it.
const (
	chatSettleTimeout = 5 * time.Second
	chatSettlePoll    = 50 * time.Millisecond
)

// localChatResumer resumes a DAG-run after a chat action as the server does,
// except that it runs the retry in the foreground: a resume only admits the
// retry, and launch runs it to its end once the action is recorded. A root
// DAG-run whose queue is configured, or that the rules place on a worker, is
// queued instead, and the queue places it. A retry that must run on a worker
// and cannot be queued is refused, which undoes the action. So is a library
// DAG's run that would be queued: no scheduler reads the library's queues. A
// retry whose sub DAG-run needs a worker that is not up is left to the
// scheduler.
type localChatResumer struct {
	ctx     *Context
	builder *launcher.SubCmdBuilder
	run     func(ctx context.Context, spec launcher.CmdSpec) error
	// libraryDAG is the DAG argument of the command when it acts on a
	// library DAG's run. The retry is addressed by it, as only the file
	// leads to the library's stores.
	libraryDAG string
	// queued reports that the resume queued the DAG-run.
	queued bool
	// scheduled reports that the scheduler resumes the DAG-run once a worker
	// is up.
	scheduled bool
	// pending is the admitted retry that launch runs, if any.
	pending *pendingRetry
}

// pendingRetry is an admitted retry of the DAG-run of opts, which takes the
// chat action over.
type pendingRetry struct {
	dag       *ir.DAG
	status    *ir.DAGRunStatus
	opts      launcher.RetryOptions
	admission interface{ Rollback(context.Context) error }
	action    chatstep.TakenAction
}

// newLocalChatResumer returns the resumer of the command that addresses its
// DAG-run with the DAG argument dagArg.
func newLocalChatResumer(ctx *Context, dagArg string, run func(context.Context, launcher.CmdSpec) error) *localChatResumer {
	builder := launcher.NewSubCmdBuilder(ctx.Config)
	if name := ctx.DAGRunMgr.Namespace(); name != "" {
		builder = builder.ForNamespace(name)
	}
	resumer := &localChatResumer{ctx: ctx, builder: builder, run: run}
	if ctx.inLibrary() {
		resumer.libraryDAG = dagArg
	}
	return resumer
}

func (r *localChatResumer) ResumeRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, action chatstep.TakenAction) error {
	repo := r.ctx.Persistence.DAGRunRepository
	attempt, err := repo.FindAttempt(ctx, ref)
	if err != nil {
		return fmt.Errorf("find attempt: %w", err)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("read DAG: %w", err)
	}
	opts := queue.EnqueueRetryOptions{Processes: r.ctx.Persistence.ProcRepository, Resume: true}
	group := status.ProcGroup
	if group == "" {
		group = dag.ProcGroup()
	}
	remote, err := r.placedOnWorker(dag, status)
	if err != nil {
		return err
	}
	pending := queue.ResumeAdmissionPending(status) && r.ctx.Persistence.QueueStore != nil
	if remote || pending || r.ctx.Config.FindQueueConfig(group) != nil {
		if err := r.ctx.checkLibraryEnqueue(); err != nil {
			return err
		}
		r.queued, err = queue.EnqueueRetry(ctx, repo, r.ctx.Persistence.QueueStore, dag, status, opts)
		return err
	}
	admission, err := queue.PrepareRetry(ctx, repo, dag, status, opts)
	if err != nil || admission == nil {
		return err
	}
	action.Watch.Keep()
	r.pending = &pendingRetry{dag: dag, status: admission.Status, opts: launcher.RetryOptions{DAGRunID: ref.ID}, admission: admission, action: action}
	return nil
}

// resumeSubRunAlone resumes the sub DAG-run without the runs that called it.
func (r *localChatResumer) resumeSubRunAlone(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID string, action chatstep.TakenAction) error {
	attempt, err := r.findSubAttempt(ctx, root, storageRoot, subDAGRunID)
	if err != nil {
		return err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("read sub-DAG status: %w", err)
	}
	// A sub DAG-run enqueued as a DAG-run of its own resumes as one.
	if storageRoot != root {
		return r.ResumeRun(ctx, storageRoot, status, action)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("read sub-DAG: %w", err)
	}
	if err := r.refuseWorker(dag, status); err != nil {
		return err
	}
	if status.Status == ir.Queued {
		return nil
	}
	if status.Status == ir.Running {
		return fmt.Errorf("sub DAG-run is not waiting for resume (status: %s)", status.Status)
	}
	admission, err := queue.PrepareRetry(ctx, r.ctx.Persistence.DAGRunRepository, dag, status, queue.EnqueueRetryOptions{
		Processes: r.ctx.Persistence.ProcRepository, Resume: true, RootDAGRun: storageRoot,
	})
	if err != nil || admission == nil {
		return err
	}
	action.Watch.Keep()
	r.pending = &pendingRetry{dag: dag, status: admission.Status, opts: launcher.RetryOptions{DAGRunID: subDAGRunID}, admission: admission, action: action}
	return nil
}

// ResumeSubRun resumes the root DAG-run through the call steps that wait on
// the sub DAG-run, so that every ancestor takes its outcome. A sub DAG-run
// that the waiting root does not call that way resumes alone.
func (r *localChatResumer) ResumeSubRun(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action chatstep.TakenAction) error {
	if storageRoot == root {
		processes := r.ctx.Persistence.ProcRepository
		resumer := pathresume.Resumer{
			Repository: r.ctx.Persistence.DAGRunRepository,
			Processes:  processes,
			Settle: func(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
				return queue.Settle(ctx, processes, attempt, status, chatSettleTimeout, chatSettlePoll)
			},
		}
		if store := r.ctx.Persistence.WorkerHeartbeatStore; store != nil {
			resumer.Workers = &queue.Workers{
				Heartbeats: store, StaleAfter: dispatch.DefaultStaleWorkerHeartbeatThreshold,
				OtherNamespace: r.ctx.dispatchNamespace() != (dispatch.NamespaceScope{}),
			}
		}
		resumed, err := resumer.Resume(ctx, root, subDAGRunID, stepName, dagrun.RetryLeafResume, func(_ context.Context, plan *pathresume.Plan) error {
			// The queue cannot carry a retry along a path.
			if err := r.refuseWorker(plan.RootDAG, plan.Status); err != nil {
				return err
			}
			action.Watch.Keep()
			r.pending = &pendingRetry{
				dag:       plan.RootDAG,
				status:    plan.Status,
				opts:      launcher.RetryOptions{DAGRunID: root.ID, Step: plan.Path.RootStep(), RetryPath: plan.Path},
				admission: plan,
				action:    action,
			}
			return nil
		})
		if errors.Is(err, queue.ErrNoWorker) {
			return r.leaveToScheduler(ctx, action)
		}
		if err != nil || resumed {
			return err
		}
	}
	return r.resumeSubRunAlone(ctx, root, storageRoot, subDAGRunID, action)
}

// outcome tells who resumes the DAG-run in place of the command, or "".
func (r *localChatResumer) outcome() string {
	switch {
	case r.queued:
		return "DAG-run queued for resume"
	case r.scheduled:
		return "the scheduler resumes the DAG-run once a worker is up"
	}
	return ""
}

// leaveToScheduler leaves the resume of action, which needs a worker that is
// not up, to the scheduler. A scheduler that cannot be looked up may run.
func (r *localChatResumer) leaveToScheduler(ctx context.Context, action chatstep.TakenAction) error {
	if err := r.ctx.checkLibraryEnqueue(); err != nil {
		return err
	}
	if registry := r.ctx.Persistence.ServiceRegistry; registry != nil {
		running, known, err := serviceregistry.Running(ctx, registry, serviceregistry.ServiceNameScheduler)
		if err != nil {
			logger.Warn(ctx, "Failed to read scheduler instances", tag.Error(err))
		}
		if known && !running {
			return queue.ErrNoScheduler
		}
	}
	if err := action.Watch.HandOver(ctx); err != nil {
		return err
	}
	r.scheduled = true
	return nil
}

// placedOnWorker reports whether the rules place a retry of the DAG-run of
// status on a worker instead of this host, as the server places its resumes.
func (r *localChatResumer) placedOnWorker(dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	coordinator := r.ctx.coordinatorEnabled()
	if dispatch.ShouldDispatchToCoordinator(dag, coordinator, r.ctx.Config.DefaultExecMode) {
		return true, nil
	}
	if !status.Parent.Zero() {
		return false, nil
	}
	worker, err := readBoundWorker(r.ctx, dag, status.TargetNodes, coordinator, status.BoundWorker)
	return worker != "", err
}

// refuseWorker refuses a retry of the DAG-run of status that runs on a worker.
func (r *localChatResumer) refuseWorker(dag *ir.DAG, status *ir.DAGRunStatus) error {
	remote, err := r.placedOnWorker(dag, status)
	if err != nil {
		return err
	}
	if remote {
		return fmt.Errorf("DAG-run %s runs on a worker, which dagu chat cannot resume; use the server's API or UI", status.DAGRunID)
	}
	return nil
}

// findSubAttempt finds the sub DAG-run under root, or as the DAG-run of its
// own that storageRoot names when it was enqueued as one.
func (r *localChatResumer) findSubAttempt(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	repo := r.ctx.Persistence.DAGRunRepository
	var (
		attempt dagrun.Attempt
		err     error
	)
	if storageRoot == root {
		attempt, err = repo.FindSubAttempt(ctx, root, subDAGRunID)
	} else {
		attempt, err = repo.FindAttempt(ctx, storageRoot)
	}
	if err != nil {
		return nil, fmt.Errorf("find sub-attempt: %w", err)
	}
	return attempt, nil
}

// launch runs the admitted retry, if any, to its end. runErr reports a retry
// that claimed the DAG-run and failed: the run's status holds its outcome,
// and the command reports it as dagu retry does. err reports a retry that
// exited before it claimed the DAG-run, whose admission and chat action are
// undone.
func (r *localChatResumer) launch(ctx context.Context) (runErr, err error) {
	pending := r.pending
	if pending == nil {
		return nil, nil
	}
	r.pending = nil
	prepared, err := runtimeenvtransport.PrepareRetry(ctx, pending.dag, pending.status, runtimeenvtransport.Options{
		BaseConfig: r.ctx.Config.Paths.BaseConfig,
	})
	if err != nil {
		err = fmt.Errorf("prepare DAG retry env: %w", err)
	} else {
		opts := pending.opts
		opts.QueueDispatch = true
		opts.TriggerActor = pending.status.TriggerActor
		opts.Target = r.libraryDAG
		if !pending.status.Root.Zero() && pending.status.Root.ID != opts.DAGRunID {
			opts.Root = pending.status.Root
		}
		if err = r.run(ctx, r.builder.Retry(prepared, opts)); err == nil {
			pending.action.Watch.Remove(ctx)
			return nil, nil
		}
	}
	// A retry that claimed the run owns its newer state, which a rollback
	// cannot change.
	ctx = context.WithoutCancel(ctx)
	rollbackErr := pending.admission.Rollback(ctx)
	if errors.Is(rollbackErr, queue.ErrRetryStaleLatest) {
		pending.action.Watch.Remove(ctx)
		return fmt.Errorf("the resumed DAG-run failed: %w", err), nil
	}
	err = fmt.Errorf("resume DAG-run: %w", err)
	if rollbackErr != nil {
		return nil, errors.Join(err, rollbackErr)
	}
	return nil, errors.Join(err, pending.action.Undo(ctx))
}
