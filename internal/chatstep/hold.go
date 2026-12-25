// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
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
	errHoldRemote    conflictError = "The run is on a worker, so its steps cannot be held."
	errHoldAgent     conflictError = "Steps of an agent DAG cannot be held."
	errHoldHandler   conflictError = "A handler cannot be held."
)

// runOwner reaches the process of a running DAG-run.
type runOwner interface {
	RingRun(ctx context.Context, dagRun ir.DAGRunRef) error
	ResolveRootStatus(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) *ir.DAGRunStatus
}

// SetHold puts the step of target, which has not started, on hold on behalf of
// by, or releases it. Repeating it changes nothing. A running DAG-run does it
// itself. A waiting one is changed in the store, and resumes when a release lets
// a step run.
func (s *Service) SetHold(ctx context.Context, target Target, held bool, by Actor) (Result, error) {
	var parked *Result
	err := s.DAGRunRepository.ChangeStep(ctx, persis.StepChange{
		Find: func(ctx context.Context) (dagrun.Attempt, *ir.DAGRunStatus, error) {
			return s.findHoldable(ctx, target)
		},
		Command: func(*ir.DAGRunStatus) (dagrun.Command, error) {
			return dagrun.NewHoldCommand(target.Step, held, by.Name, s.now())
		},
		Ring: s.Owner.RingRun,
		Parked: func(_ *ir.DAGRunStatus, cmd dagrun.Command) (bool, error) {
			result, err := s.apply(ctx, target, holdAction(cmd, held))
			parked = &result
			return true, err
		},
	})
	act := holdAction(dagrun.Command{}, held)
	refused, isRefused := errors.AsType[*dagrun.RefusedError](err)
	switch {
	case parked != nil:
		return *parked, err
	case errors.Is(err, dagrun.ErrCommandPending):
		s.audit(ctx, target, act, false)
		return Result{}, ErrPending
	case errors.Is(err, dagrun.ErrCommandUnsupported):
		return Result{}, errHoldOldOwner
	case isRefused:
		return Result{}, holdRefusal(refused.Reason)
	case err != nil:
		return Result{}, err
	}
	s.audit(ctx, target, act, false)
	return Result{}, nil
}

func holdRefusal(reason string) error {
	switch reason {
	case dagrun.RefusedUnsupported:
		return errHoldOldOwner
	case dagrun.RefusedStarted:
		return errHoldStarted
	case dagrun.RefusedStopping:
		return errHoldStopping
	}
	return errHoldFinishing
}

// ownedRun is the DAG-run of a target.
type ownedRun struct {
	attempt dagrun.Attempt
	status  *ir.DAGRunStatus
	// storageRoot is the DAG-run whose storage holds it (see findAttempt), and root
	// the status of that when it is another one.
	storageRoot ir.DAGRunRef
	root        *ir.DAGRunStatus
}

// findOwned returns the DAG-run of target in its latest attempt, and checks that
// the caller may act on it, and on its root if needsRoot is set.
func (s *Service) findOwned(ctx context.Context, target Target, needsRoot bool) (run ownedRun, err error) {
	if run.attempt, run.storageRoot, err = s.findAttempt(ctx, target); err != nil {
		return run, err
	}
	if run.status, err = run.attempt.ReadStatusUncached(ctx); err != nil {
		return run, fmt.Errorf("read DAG-run status: %w", err)
	}
	if err := s.authorize(ctx, run.status); err != nil {
		return run, err
	}
	if run.storageRoot == run.status.DAGRun() {
		run.status = s.Owner.ResolveRootStatus(ctx, run.attempt, run.status)
		return run, nil
	}
	if run.root, err = s.readStatus(ctx, target.Root); err == nil && needsRoot {
		err = s.authorize(ctx, run.root)
	}
	return run, err
}

// findHoldable returns the latest attempt of the running or waiting DAG-run of
// target and its status, and checks that its steps can be held.
func (s *Service) findHoldable(ctx context.Context, target Target) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	run, err := s.findOwned(ctx, target, true)
	if err != nil {
		return nil, nil, err
	}
	status := run.status
	node, err := findNode(status, target.Step)
	switch {
	case err != nil:
		return nil, nil, err
	case !slices.Contains(status.Nodes, node):
		return nil, nil, errHoldHandler
	case status.Status != ir.Running && status.Status != ir.Waiting:
		return nil, nil, errHoldNotActive
	case dispatch.IsRemoteWorkerID(status.WorkerID):
		return nil, nil, errHoldRemote
	case slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Step.Name == ir.AgentStepName }):
		return nil, nil, errHoldAgent
	}
	return run.attempt, status, nil
}

// holdAction returns the action of cmd, which holds or releases a step, on a
// waiting DAG-run.
func holdAction(cmd dagrun.Command, held bool) action {
	act := action{
		audit: AuditRelease,
		check: func(*ir.Node) error { return nil },
		apply: func(_ *ir.DAGRunStatus, node *ir.Node) error {
			hold, refusal := cmd.Hold(node.Hold, node.Status != ir.NodeNotStarted)
			if refusal != "" {
				return errHoldStarted
			}
			if node.Hold != nil && hold == nil && node.Status == ir.NodeWaiting {
				node.Status = ir.NodeNotStarted
			}
			node.Hold = hold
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
