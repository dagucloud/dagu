// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/rerun"
)

// Audit actions of Decide, with the prefix "sub_" for a sub DAG-run.
const (
	AuditApprove  = "dag_step_approve"
	AuditReject   = "dag_step_reject"
	AuditPushBack = "dag_step_push_back"
)

// Decide settles the approval gate of target, which waits, on behalf of by. A
// running DAG-run does it itself and goes on. A waiting one is changed in the
// store, and resumes when the decision lets a step run. An approval and a
// rejection stay stored when the resume fails, which the result reports. The
// error is a dagrun.DecisionRefusal when the gate cannot be decided.
func (s *Service) Decide(ctx context.Context, target Target, decision dagrun.Decision, by Actor) (Result, error) {
	decision.ActorID = by.ID
	act := decisionAction(decision)
	var run ownedRun
	var parked *Result
	decided, err := s.DAGRunRepository.DecideStep(ctx, persis.StepDecision{
		Decision: decision, Step: target.Step, Actor: by.Name, At: s.now(),
	}, persis.StepChange{
		Find: func(ctx context.Context) (_ dagrun.Attempt, _ *ir.DAGRunStatus, err error) {
			run, err = s.findDecidable(ctx, target, decision.Outcome)
			return run.attempt, run.status, err
		},
		Ring: s.Owner.RingRun,
		Parked: func(status *ir.DAGRunStatus, cmd dagrun.Command) (bool, error) {
			act.apply = func(latest *ir.DAGRunStatus, node *ir.Node) error {
				_, err := cmd.Decide(latest)
				act.noteDecision(node)
				return err
			}
			if act.ends {
				// The ancestors that wait on a rejected child run take its result.
				act.resume = func(*ir.DAGRunStatus, *ir.Node) bool { return run.root != nil }
			}
			result, err := s.applyTo(ctx, target, run.storageRoot, status, act)
			if errors.Is(err, ErrConflict) {
				return false, nil
			}
			parked = &result
			return true, err
		},
	})
	switch {
	case errors.Is(err, dagrun.ErrCommandPending):
		s.audit(ctx, target, act, false)
		return Result{}, ErrPending
	case errors.Is(err, dagrun.ErrCommandUnsupported):
		return Result{}, notWaiting(runKind(target), ir.Running)
	case err != nil:
		return Result{}, err
	case parked != nil:
		return *parked, nil
	}
	node, err := findNode(decided, target.Step)
	if err != nil {
		return Result{}, err
	}
	act.noteDecision(node)
	s.audit(ctx, target, act, true)
	return Result{Resumed: true, Iteration: node.ApprovalIteration}, nil
}

// noteDecision adds to the audit record what the decision left on node.
func (a action) noteDecision(node *ir.Node) {
	if a.audit == AuditPushBack {
		a.details["approval_iteration"] = node.ApprovalIteration
	}
}

// checkCarried returns nil when another action has resumed the DAG-run of target
// together with the decision about waiting, the step before it, although its own
// resume failed with err. It returns an ErrConflict when the run went on without
// the decision, and err when it has not gone on.
func (s *Service) checkCarried(ctx context.Context, target Target, attemptID string, waiting *ir.Node, err error) error {
	attempt, _, findErr := s.findAttempt(ctx, target)
	if findErr != nil {
		return err
	}
	latest, readErr := attempt.ReadStatusUncached(ctx)
	if readErr != nil || latest.Status == ir.Waiting && latest.AttemptID == attemptID {
		return err
	}
	node, findErr := findNode(latest, target.Step)
	if findErr != nil {
		return err
	}
	if node.Status == ir.NodeWaiting && dagrun.SameExecution(node, waiting) {
		return fmt.Errorf("%w: the DAG-run went on without the decision", ErrConflict)
	}
	return nil
}

// decisionAction returns the action of decision on a waiting DAG-run, without
// what it changes.
func decisionAction(decision dagrun.Decision) action {
	act := action{
		audit:     AuditApprove,
		details:   map[string]any{},
		decides:   true,
		keeps:     true,
		whenReady: true,
		check:     func(*ir.Node) error { return nil },
		resume:    func(status *ir.DAGRunStatus, _ *ir.Node) bool { return rerun.CanContinue(status) },
	}
	switch decision.Outcome { //nolint:exhaustive // Human tasks are completed by their own service.
	case dagrun.OutcomeRejected:
		act.audit = AuditReject
		act.ends = true
		if decision.Reason != nil {
			act.details["reason"] = *decision.Reason
		}
	case dagrun.OutcomePushedBack:
		act.audit = AuditPushBack
		act.keeps, act.whenReady = false, false
		act.resume = func(*ir.DAGRunStatus, *ir.Node) bool { return true }
	}
	return act
}

// findDecidable returns the DAG-run of target with its settled status, and checks
// that a step of it can be decided.
func (s *Service) findDecidable(ctx context.Context, target Target, outcome dagrun.Outcome) (ownedRun, error) {
	run, err := s.findOwned(ctx, target, outcome == dagrun.OutcomePushedBack)
	if err != nil {
		return run, err
	}
	if run.status, err = s.waitSettled(ctx, run.attempt, run.status); err != nil {
		return run, fmt.Errorf("error waiting for DAG-run to settle: %w", err)
	}
	if !persis.TakesDecisions(run.status) {
		return run, notWaiting(runKind(target), run.status.Status)
	}
	if !slices.ContainsFunc(run.status.Nodes, func(node *ir.Node) bool { return node.Step.Name == target.Step }) {
		return run, fmt.Errorf("%w: step %s in DAG-run %s", ErrStepNotFound, target.Step, run.status.DAGRunID)
	}
	if run.root == nil || run.status.Status != ir.Waiting {
		return run, nil
	}
	// The waiting child run continues with its root.
	root, err := pathresume.AwaitRoot(ctx, s.DAGRunRepository, target.Root, run.root, run.status, s.settleTimeout(), s.pollInterval())
	if err != nil {
		return run, fmt.Errorf("error waiting for root DAG-run to settle: %w", err)
	}
	if root.Status != ir.Waiting {
		return run, notWaiting("root dag-run", root.Status)
	}
	return run, nil
}

// notWaiting refuses a decision about a run that cannot take it.
func notWaiting(run string, status ir.Status) error {
	return dagrun.DecisionRefusal(fmt.Sprintf("%s is not waiting for approval (status: %s)", run, status))
}

func runKind(target Target) string {
	if target.SubDAGRunID != "" {
		return "sub DAG-run"
	}
	return "dag-run"
}
