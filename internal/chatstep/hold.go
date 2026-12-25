// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/rerun"
)

// Audit actions of SetHold, with the prefix "sub_" for a sub DAG-run.
const (
	AuditHold    = "dag_step_hold"
	AuditRelease = "dag_step_release"
)

// holdAnswerTimeout is how long SetHold waits for the answer of a running
// DAG-run. It covers a lost bell, after which the run looks at its control log
// every five seconds.
const holdAnswerTimeout = 7 * time.Second

// ErrPending reports that a running DAG-run has not answered in time. It can
// still hold or release the step.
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
	// A caller that leaves must not hide whether the run took the command.
	answerCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holdAnswerTimeout)
	defer cancel()
	for {
		cmd, err := dagrun.NewHoldCommand(target.Step, held, by.Name, s.now())
		if err != nil {
			return Result{}, err
		}
		act := holdAction(cmd, held)
		attempt, status, err := s.findHoldable(ctx, target)
		if err != nil {
			return Result{}, err
		}
		if status.Status == ir.Waiting {
			return s.apply(ctx, target, act)
		}
		answer, err := s.DAGRunRepository.SubmitStepCommand(answerCtx, attempt, cmd, func() error {
			return s.Owner.RingRun(answerCtx, status.DAGRun())
		})
		switch {
		case errors.Is(err, dagrun.ErrStepsEnded):
			// A run that waits next still runs its on_wait handler.
		case errors.Is(err, dagrun.ErrCommandPending):
			s.audit(ctx, target, act, false)
			return Result{}, ErrPending
		case errors.Is(err, dagrun.ErrCommandUnsupported) || answer.Reason == dagrun.RefusedUnsupported:
			return Result{}, errHoldOldOwner
		case err != nil:
			return Result{}, err
		case answer.Verdict == ir.CommandApplied:
			s.audit(ctx, target, act, false)
			return Result{}, nil
		case answer.Reason == dagrun.RefusedStarted:
			return Result{}, errHoldStarted
		case answer.Reason == dagrun.RefusedStopping:
			return Result{}, errHoldStopping
		}
		// The run waits or has ended, or is about to.
		select {
		case <-time.After(s.pollInterval()):
		case <-answerCtx.Done():
			return Result{}, errHoldFinishing
		}
	}
}

// findHoldable returns the latest attempt of the running or waiting DAG-run of
// target and its status, and checks that the caller may act on it and that its
// steps can be held.
func (s *Service) findHoldable(ctx context.Context, target Target) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	attempt, storageRoot, err := s.findAttempt(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.authorize(ctx, status); err != nil {
		return nil, nil, err
	}
	if storageRoot == status.DAGRun() {
		status = s.Owner.ResolveRootStatus(ctx, attempt, status)
	} else {
		root, err := s.readStatus(ctx, target.Root)
		if err != nil {
			return nil, nil, err
		}
		if err := s.authorize(ctx, root); err != nil {
			return nil, nil, err
		}
	}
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
	return attempt, status, nil
}

// holdAction returns the action of cmd, which holds or releases a step, on a
// waiting DAG-run.
func holdAction(cmd dagrun.Command, held bool) action {
	act := action{
		audit: AuditRelease,
		check: func(*ir.Node) error { return nil },
		apply: func(node *ir.Node) error {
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
