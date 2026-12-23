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
// queued instead, and the queue places it. The queue cannot carry a sub DAG-run
// or a retry along a path, so the scheduler resumes one that runs on a worker.
// A resume that no scheduler would take, as in a library, is refused, which
// undoes the action.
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
	// scheduled reports that the resume is left to the scheduler.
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
		if err := r.requireScheduler(ctx); err != nil {
			return err
		}
		opts.Conditions = r.resumer().QueuedConditions(ctx, dag, status)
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
	if status.Status == ir.Queued {
		return nil
	}
	if status.Status == ir.Running {
		return fmt.Errorf("sub DAG-run is not waiting for resume (status: %s)", status.Status)
	}
	err = r.resumer().ResumeAlone(ctx, storageRoot, dag, status, func(ctx context.Context, admission *queue.RetryAdmission) error {
		if err := r.refuseWorker(ctx, dag, status, ir.RetryAgentOwnerWorkerID(status, "", false)); err != nil {
			return err
		}
		action.Watch.Keep()
		r.pending = &pendingRetry{dag: dag, status: admission.Status, opts: launcher.RetryOptions{DAGRunID: subDAGRunID}, admission: admission, action: action}
		return nil
	})
	return r.leaveToScheduler(ctx, err, action)
}

// ResumeSubRun resumes the root DAG-run through the call steps that wait on
// the sub DAG-run, so that every ancestor takes its outcome. A sub DAG-run
// that the waiting root does not call that way resumes alone.
func (r *localChatResumer) ResumeSubRun(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action chatstep.TakenAction) error {
	if storageRoot == root {
		resumed, err := r.resumer().Resume(ctx, root, subDAGRunID, stepName, dagrun.RetryLeafResume, func(ctx context.Context, plan *pathresume.Plan) error {
			if err := r.refuseWorker(ctx, plan.RootDAG, plan.Status, plan.Owner); err != nil {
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
		if err != nil || resumed {
			return r.leaveToScheduler(ctx, err, action)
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
		return "the scheduler resumes the DAG-run"
	}
	return ""
}

func (r *localChatResumer) resumer() pathresume.Resumer {
	processes := r.ctx.Persistence.ProcRepository
	resumer := pathresume.Resumer{
		Repository: r.ctx.Persistence.DAGRunRepository,
		Processes:  processes,
		Settle: func(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
			return queue.Settle(ctx, processes, attempt, status, chatSettleTimeout, chatSettlePoll)
		},
		AnyWorker: r.goesToAnyWorker,
	}
	if store := r.ctx.Persistence.WorkerHeartbeatStore; store != nil {
		resumer.Workers = &queue.Workers{
			Heartbeats: store, Certificates: r.ctx.workerCertificateStore(),
			OtherNamespace: r.ctx.dispatchNamespace() != (dispatch.NamespaceScope{}),
		}
	}
	return resumer
}

// placedOnWorker reports whether the rules place a retry of the DAG-run of
// status on a worker instead of this host, as the server places its resumes.
func (r *localChatResumer) placedOnWorker(dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if dispatch.ShouldDispatchToCoordinator(dag, r.ctx.coordinatorEnabled(), r.ctx.Config.DefaultExecMode) {
		return true, nil
	}
	worker, err := r.boundWorker(dag, status)
	return worker != "", err
}

// goesToAnyWorker reports whether the rules place a retry of the DAG-run of
// status on whichever worker dag selects.
func (r *localChatResumer) goesToAnyWorker(_ context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if !dispatch.ShouldDispatchToCoordinator(dag, r.ctx.coordinatorEnabled(), r.ctx.Config.DefaultExecMode) {
		return false, nil
	}
	worker, err := r.boundWorker(dag, status)
	return worker == "", err
}

// boundWorker returns the worker of the node that the DAG-run of status is
// bound to, or "".
func (r *localChatResumer) boundWorker(dag *ir.DAG, status *ir.DAGRunStatus) (string, error) {
	if !status.Parent.Zero() {
		return "", nil
	}
	return readBoundWorker(r.ctx, dag, status.TargetNodes, r.ctx.coordinatorEnabled(), status.BoundWorker)
}

// errOnWorker refuses to run a retry in the foreground that any worker which
// its DAG selects can run.
var errOnWorker = errors.New("the DAG-run runs on a worker")

// refuseWorker refuses a retry of the DAG-run of status that runs on a worker:
// with errOnWorker, unless only one worker can run it. owner is the worker
// that holds the agent sessions of the DAG-run, or "".
func (r *localChatResumer) refuseWorker(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, owner string) error {
	remote, err := r.placedOnWorker(dag, status)
	if err != nil || !remote {
		return err
	}
	anyWorker, err := r.goesToAnyWorker(ctx, dag, status)
	if err != nil {
		return err
	}
	if anyWorker && owner == "" {
		return errOnWorker
	}
	return fmt.Errorf("DAG-run %s runs on one worker, on which dagu chat cannot resume it; use the server's API or UI", status.DAGRunID)
}

// leaveToScheduler leaves the resume of action to the scheduler when err, the
// error of the resume, tells that it runs on a worker. Any other err is
// returned.
func (r *localChatResumer) leaveToScheduler(ctx context.Context, err error, action chatstep.TakenAction) error {
	wait, waits := errors.AsType[*pathresume.WorkerWait](err)
	if !waits && !errors.Is(err, errOnWorker) {
		return err
	}
	if err := r.requireScheduler(ctx); err != nil {
		return err
	}
	if err := action.Watch.HandOver(ctx); err != nil {
		return err
	}
	r.scheduled = true
	if waits {
		// The scheduler records the wait too when it looks at the resume.
		if err := wait.Record(ctx, r.ctx.Persistence.DAGRunRepository); err != nil {
			logger.Warn(ctx, "Failed to record that a resumed run waits for a worker", tag.Error(err))
		}
	}
	return nil
}

// requireScheduler refuses to leave a DAG-run to the scheduler when none would
// take it. A scheduler that cannot be looked up may run.
func (r *localChatResumer) requireScheduler(ctx context.Context) error {
	if err := r.ctx.checkLibraryEnqueue(); err != nil {
		return err
	}
	registry := r.ctx.Persistence.ServiceRegistry
	if registry == nil {
		return nil
	}
	running, known, err := serviceregistry.Running(ctx, registry, serviceregistry.ServiceNameScheduler)
	if err != nil {
		logger.Warn(ctx, "Failed to read scheduler instances", tag.Error(err))
	}
	if known && !running {
		return queue.ErrNoScheduler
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
