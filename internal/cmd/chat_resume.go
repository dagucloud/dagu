// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/queue"
	runtimeenvtransport "github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
)

// localChatResumer resumes a DAG-run after a chat action in a retry process
// that it runs to its end, as the server resumes one in a process that it
// starts. A root DAG-run whose queue is configured is queued instead.
type localChatResumer struct {
	ctx     *Context
	builder *launcher.SubCmdBuilder
	run     func(ctx context.Context, spec launcher.CmdSpec) error
	// queued reports that the last resume queued the DAG-run.
	queued bool
}

func newLocalChatResumer(ctx *Context, run func(context.Context, launcher.CmdSpec) error) *localChatResumer {
	builder := launcher.NewSubCmdBuilder(ctx.Config)
	if name := ctx.DAGRunMgr.Project(); name != "" {
		builder = builder.ForProject(name)
	}
	return &localChatResumer{ctx: ctx, builder: builder, run: run}
}

func (r *localChatResumer) ResumeRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus) error {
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
	if r.ctx.Config.FindQueueConfig(group) != nil {
		r.queued, err = queue.EnqueueRetry(ctx, repo, r.ctx.Persistence.QueueStore, dag, status, opts)
		return err
	}
	admission, err := queue.PrepareRetry(ctx, repo, dag, status, opts)
	if err != nil || admission == nil {
		return err
	}
	return r.launch(ctx, dag, admission.Status, launcher.RetryOptions{DAGRunID: ref.ID}, admission)
}

func (r *localChatResumer) ResumeSubRun(ctx context.Context, root ir.DAGRunRef, subDAGRunID string) error {
	dag, status, err := r.readSubRun(ctx, root, subDAGRunID)
	if err != nil {
		return err
	}
	admission, err := queue.PrepareRetry(ctx, r.ctx.Persistence.DAGRunRepository, dag, status, queue.EnqueueRetryOptions{
		Processes: r.ctx.Persistence.ProcRepository, Resume: true, RootDAGRun: root,
	})
	if err != nil || admission == nil {
		return err
	}
	return r.launch(ctx, dag, admission.Status, launcher.RetryOptions{DAGRunID: subDAGRunID}, admission)
}

// ResumeResolvedSubRun resumes the root DAG-run through the call steps that
// wait on the sub DAG-run, so that every ancestor takes its outcome. A sub
// DAG-run that no waiting root calls that way resumes alone.
func (r *localChatResumer) ResumeResolvedSubRun(ctx context.Context, root ir.DAGRunRef, subDAGRunID, stepName string) error {
	repo := r.ctx.Persistence.DAGRunRepository
	resolved, subStatus, err := repo.ResolveRetryPath(ctx, root, subDAGRunID, stepName)
	if errors.Is(err, dagrun.ErrInvalidRetryPath) || errors.Is(err, dagrun.ErrRepeatingStepTarget) {
		return r.ResumeSubRun(ctx, root, subDAGRunID)
	}
	if err != nil {
		return fmt.Errorf("resolve sub DAG-run path: %w", err)
	}
	path := dagrun.RetryPath{Hops: resolved.Hops, Leaf: dagrun.RetryLeafResume}
	rootAttempt, err := repo.FindAttempt(ctx, root)
	if err != nil {
		return fmt.Errorf("find root attempt: %w", err)
	}
	rootStatus, err := rootAttempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("read root status: %w", err)
	}
	if rootStatus.Status != ir.Waiting || humantask.ValidateRetry(rootStatus, path.RootStep()) != nil {
		return r.ResumeSubRun(ctx, root, subDAGRunID)
	}
	rootDAG, err := rootAttempt.ReadDAG(ctx)
	if err != nil {
		return fmt.Errorf("read root DAG: %w", err)
	}
	subDAG, _, err := r.readSubRun(ctx, root, subDAGRunID)
	if err != nil {
		return err
	}
	processes := r.ctx.Persistence.ProcRepository
	subAdmission, err := queue.PrepareRetry(ctx, repo, subDAG, subStatus, queue.EnqueueRetryOptions{
		Processes: processes, Resume: true, RootDAGRun: root,
	})
	if err != nil || subAdmission == nil {
		return err
	}
	rootAdmission, err := queue.PrepareRetry(ctx, repo, rootDAG, rootStatus, queue.EnqueueRetryOptions{
		Processes: processes, Resume: true,
	})
	if err != nil || rootAdmission == nil {
		return errors.Join(err, rollbackAdmission(ctx, subAdmission))
	}
	// The root retry claims the sub DAG-run's checkpoint, so a rollback
	// restores the root first.
	return r.launch(ctx, rootDAG, rootAdmission.Status, launcher.RetryOptions{
		DAGRunID: root.ID, Step: path.RootStep(), RetryPath: path,
	}, rootAdmission, subAdmission)
}

func (r *localChatResumer) readSubRun(ctx context.Context, root ir.DAGRunRef, subDAGRunID string) (*ir.DAG, *ir.DAGRunStatus, error) {
	attempt, err := r.ctx.Persistence.DAGRunRepository.FindSubAttempt(ctx, root, subDAGRunID)
	if err != nil {
		return nil, nil, fmt.Errorf("find sub-attempt: %w", err)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read sub-DAG: %w", err)
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read sub-DAG status: %w", err)
	}
	return dag, status, nil
}

// launch runs the retry of the admitted checkpoint status of dag to its end.
// When the retry fails before it claims the checkpoint, the admissions are
// rolled back in order. A retry that claimed it ran, and the run's status
// holds its outcome.
func (r *localChatResumer) launch(
	ctx context.Context,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts launcher.RetryOptions,
	admissions ...*queue.RetryAdmission,
) error {
	prepared, err := r.prepareDAG(ctx, dag, status)
	if err == nil {
		opts.QueueDispatch = true
		opts.TriggerActor = status.TriggerActor
		if !status.Root.Zero() && status.Root.ID != opts.DAGRunID {
			opts.Root = status.Root
		}
		if err = r.run(ctx, r.builder.Retry(prepared, opts)); err == nil {
			return nil
		}
	}
	for _, admission := range admissions {
		rollbackErr := admission.Rollback(ctx)
		if errors.Is(rollbackErr, queue.ErrRetryStaleLatest) {
			return nil
		}
		if rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	return err
}

// prepareDAG resolves the environment of dag for the retry process, as the
// server does before it starts one.
func (r *localChatResumer) prepareDAG(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (*ir.DAG, error) {
	result, err := runtimeenvtransport.Resolve(ctx, dag, status.ParamsList, runtimeenvtransport.Options{
		BaseConfig: r.ctx.Config.Paths.BaseConfig,
	})
	if err != nil {
		return nil, fmt.Errorf("prepare DAG retry env: %w", err)
	}
	for _, warning := range result.Warnings {
		logger.Warn(ctx, warning)
	}
	prepared := dag.Clone()
	prepared.Env = result.Env
	if status.ParallelItem != "" {
		prepared.Env = append(prepared.Env,
			ir.ParallelItemVariable+"="+status.ParallelItem,
			runenv.EnvKeyParallelItem+"="+status.ParallelItem,
		)
	}
	prepared.RuntimeResolved = true
	return prepared, nil
}

func rollbackAdmission(ctx context.Context, admission *queue.RetryAdmission) error {
	if err := admission.Rollback(ctx); err != nil && !errors.Is(err, queue.ErrRetryStaleLatest) {
		return err
	}
	return nil
}
