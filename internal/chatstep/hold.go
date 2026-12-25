// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/rerun"
)

// Audit actions of SetHold, with the prefix "sub_" for a sub DAG-run.
const (
	AuditHold    = "dag_step_hold"
	AuditRelease = "dag_step_release"
)

// ErrPending reports that a running DAG-run has not answered in time. It can
// still hold, release, or decide the step.
var ErrPending = errors.New("the run has not answered yet and may still do this, so check it before trying again")

const (
	errHoldStarted   conflictError = "The step has started already or cannot run anymore, so it cannot be held."
	errHoldNotActive conflictError = "Steps can be held and released only while their run is running or waiting."
	errHoldStopping  conflictError = "The run was told to stop."
	errHoldFinishing conflictError = "The run has nothing left to run now, but has not finished. Try again in a moment."
	errHoldOldOwner  conflictError = "An older version of Dagu started the run, so its steps cannot be held."
	errHoldWorker    conflictError = "The worker of the run or the coordinator cannot do this: one of them runs an older version of Dagu, or the coordinator is not reachable."
	errHoldAgent     conflictError = "Steps of an agent DAG cannot be held."
	errHoldHandler   conflictError = "A handler cannot be held."
)

// errAgentWorker refuses to continue a waiting child run whose agent session is on
// a worker, since the run could go on where the session is not.
const errAgentWorker = rerun.Refusal("The child run or a run above it is on a worker, so its agent session can continue only once the root run waits too.")

// runOwner reaches the process of a running DAG-run.
type runOwner interface {
	RingRun(ctx context.Context, run *ir.DAGRunStatus, cmd dagrun.Command) error
	ResolveRootStatus(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) *ir.DAGRunStatus
}

// SetHold puts the step of target, which has not started, on hold on behalf of
// by, or releases it. Repeating it changes nothing. A running DAG-run does it
// itself. A waiting one is changed in the store, and resumes when a release lets
// a step run.
func (s *Service) SetHold(ctx context.Context, target Target, held bool, by Actor) (Result, error) {
	var run ownedRun
	var parked *Result
	err := s.DAGRunRepository.ChangeStep(ctx, persis.StepChange{
		Find: func(ctx context.Context) (_ persis.StepRun, err error) {
			run, err = s.findHoldable(ctx, target)
			return run.StepRun, err
		},
		Command: func(run persis.StepRun) (dagrun.Command, error) {
			cmd, err := dagrun.NewHoldCommand(dagrun.Target{Path: run.Path, Step: target.Step}, held, by.Name, s.now())
			// An older coordinator could continue the run on an older worker, which
			// would start the step.
			if err == nil && held && run.Status.Status == ir.Waiting && dispatch.IsRemoteWorkerID(run.Status.WorkerID) &&
				s.Owner.RingRun(ctx, run.Status, cmd) != nil {
				err = errHoldWorker
			}
			return cmd, err
		},
		Ring: s.Owner.RingRun,
		Parked: func(status *ir.DAGRunStatus, cmd dagrun.Command) (bool, error) {
			result, err := s.applyTo(ctx, target, run.storageRoot, status, holdAction(cmd, held))
			if errors.Is(err, ErrConflict) && !errors.Is(err, errHoldStarted) {
				return false, nil
			}
			parked = &result
			return true, err
		},
	})
	act := holdAction(dagrun.Command{}, held)
	refused, isRefused := errors.AsType[*dagrun.RefusedError](err)
	unreachable, isUnreachable := errors.AsType[rerun.Refusal](err)
	switch {
	case parked != nil:
		return *parked, err
	case errors.Is(err, dagrun.ErrCommandPending):
		s.audit(ctx, target, act, false)
		return Result{}, ErrPending
	case isRefused && refused.Reason == dagrun.RefusedUnsupported, errors.Is(err, dagrun.ErrCommandUnsupported):
		if run.ownerOnWorker() {
			return Result{}, errHoldWorker
		}
		return Result{}, errHoldOldOwner
	case isRefused:
		return Result{}, holdRefusal(refused)
	case isUnreachable:
		return Result{}, conflictError(unreachable)
	case err != nil:
		return Result{}, err
	}
	s.audit(ctx, target, act, run.Owner != nil && childGoesOn(ctx, run))
	return Result{}, nil
}

func holdRefusal(refused *dagrun.RefusedError) error {
	switch refused.Reason {
	case dagrun.RefusedStarted:
		return errHoldStarted
	case dagrun.RefusedStopping:
		return errHoldStopping
	case dagrun.RefusedQueued:
		if refused.Blocker != "" {
			return conflictError(fmt.Sprintf(
				"Step %q, which calls the run, waits to run again, such as for a free slot. Try again once it has started.", refused.Blocker))
		}
		return errHoldNotActive
	}
	return errHoldFinishing
}

// ownedRun is the DAG-run of a target.
type ownedRun struct {
	persis.StepRun
	// storageRoot is the DAG-run whose storage holds it (see findAttempt), and root
	// the latest attempt of that when it is another one.
	storageRoot ir.DAGRunRef
	root        *persis.RetryPathRun
}

// ownerOnWorker reports whether a worker runs the run that changes the steps of r.
func (r ownedRun) ownerOnWorker() bool {
	owner := r.Status
	if r.Owner != nil {
		owner = r.Owner.Status
	}
	return dispatch.IsRemoteWorkerID(owner.WorkerID)
}

// findOwned returns the DAG-run of target in its latest attempt, and checks that
// the caller may act on it, and on its root if needsRoot is set.
func (s *Service) findOwned(ctx context.Context, target Target, needsRoot bool) (run ownedRun, err error) {
	if run.Attempt, run.storageRoot, err = s.findAttempt(ctx, target); err != nil {
		return run, err
	}
	if run.Status, err = run.Attempt.ReadStatusUncached(ctx); err != nil {
		return run, fmt.Errorf("read DAG-run status: %w", err)
	}
	if err := s.authorize(ctx, run.Status); err != nil {
		return run, err
	}
	if run.storageRoot == run.Status.DAGRun() {
		run.Status = s.Owner.ResolveRootStatus(ctx, run.Attempt, run.Status)
		if needsRoot && run.storageRoot != target.Root {
			// dag.enqueue started the run, which the root only lists.
			status, err := s.readStatus(ctx, target.Root)
			if err != nil {
				return run, fmt.Errorf("read root DAG-run status: %w", err)
			}
			if err := s.authorize(ctx, status); err != nil {
				return run, err
			}
		}
	} else {
		attempt, err := s.DAGRunRepository.FindAttempt(ctx, target.Root)
		if err != nil {
			return run, err
		}
		status, err := attempt.ReadStatusUncached(ctx)
		if err != nil {
			return run, fmt.Errorf("read root DAG-run status: %w", err)
		}
		run.root = &persis.RetryPathRun{Attempt: attempt, Status: s.Owner.ResolveRootStatus(ctx, attempt, status)}
		if needsRoot {
			if err := s.authorize(ctx, status); err != nil {
				return run, err
			}
		}
	}
	if run.Status, err = s.waitSettled(ctx, run.Attempt, run.Status); err != nil {
		return run, fmt.Errorf("error waiting for DAG-run to settle: %w", err)
	}
	return run, nil
}

// withOwner adds the owner of run, a sub DAG-run that waits below a root that does
// not: a running run above it, or else the root. A root that cannot change run may be
// about to wait, as it does a moment after run, and then run needs no owner.
// needsHost is that of the action.
func (s *Service) withOwner(ctx context.Context, run ownedRun, needsHost bool) (ownedRun, error) {
	if run.root == nil || run.Status.Status != ir.Waiting || run.root.Status.Status == ir.Waiting {
		return run, nil
	}
	if run.root.Status.Status != ir.Running {
		run.Owner = run.root
		return run, nil
	}
	owned, err := rerun.WaitingChild(ctx, s.DAGRunRepository, *run.root, run.Status.DAGRunID)
	if err == nil && needsHost && owned.Owner != nil &&
		(dispatch.IsRemoteWorkerID(owned.Status.WorkerID) || dispatch.IsRemoteWorkerID(owned.Owner.Status.WorkerID)) {
		err = errAgentWorker
	}
	if _, unreachable := errors.AsType[rerun.Refusal](err); unreachable {
		root, awaitErr := pathresume.AwaitRoot(ctx, s.DAGRunRepository, run.storageRoot, run.root.Status, run.Status, s.settleTimeout(), s.pollInterval())
		if awaitErr == nil && root.Status == ir.Waiting {
			return run, nil
		}
	}
	run.StepRun = owned
	return run, err
}

// findHoldable returns the running or waiting DAG-run of target, and checks that its
// steps can be held.
func (s *Service) findHoldable(ctx context.Context, target Target) (ownedRun, error) {
	run, err := s.findOwned(ctx, target, true)
	if err != nil {
		return run, err
	}
	status := run.Status
	node, err := findNode(status, target.Step)
	switch {
	case err != nil:
		return run, err
	case !slices.Contains(status.Nodes, node):
		return run, errHoldHandler
	case status.Status != ir.Running && status.Status != ir.Waiting:
		return run, errHoldNotActive
	case slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Step.Name == ir.AgentStepName }):
		return run, errHoldAgent
	}
	if run, err = s.withOwner(ctx, run, false); err == nil && run.Owner != nil && run.Owner.Status.Status.IsTerminal() {
		return run, errHoldNotActive
	}
	return run, err
}

// childGoesOn reports whether run, a sub DAG-run that waited, goes on after its
// owner changed it. Only the stored status tells, since the owner may have applied
// the change of another person in between.
func childGoesOn(ctx context.Context, run ownedRun) bool {
	status, err := run.Attempt.ReadStatusUncached(context.WithoutCancel(ctx))
	if err != nil {
		logger.Warn(ctx, "Failed to read the changed sub DAG-run", tag.SubRunID(run.Status.DAGRunID), tag.Error(err))
		return false
	}
	return status.Status != ir.Waiting
}

// holdAction returns the action of cmd, which holds or releases a step, on a
// waiting DAG-run.
func holdAction(cmd dagrun.Command, held bool) action {
	act := action{
		audit: AuditRelease,
		apply: func(_ *ir.DAGRunStatus, node *ir.Node) error {
			if refusal := cmd.ApplyHold(node); refusal != "" {
				return errHoldStarted
			}
			return nil
		},
		whenReady: true,
		resume: func(status *ir.DAGRunStatus, _ *ir.Node) bool {
			return !held && rerun.CanContinue(status)
		},
	}
	if held {
		act.audit = AuditHold
	}
	return act
}
