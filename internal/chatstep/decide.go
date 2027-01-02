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
	reviewed := target.Iteration
	at := s.now()
	return s.decide(ctx, target, decisionAction(decision), func(target dagrun.Target) (dagrun.Command, error) {
		if reviewed != nil && *reviewed != target.Iteration {
			return dagrun.Command{}, conflictError(fmt.Sprintf(
				"Step %s has changed since you read it: it is at iteration %d, not %d. Check its new result first.",
				target.Step, target.Iteration, *reviewed))
		}
		return dagrun.NewDecisionCommand(target, decision, by.Name, at)
	})
}

// decide applies the command of newCommand, which act describes, to the step of
// target with the owner of its run.
func (s *Service) decide(ctx context.Context, target Target, act action, newCommand persis.StepCommand) (Result, error) {
	var run ownedRun
	var parked *Result
	decided, err := s.DAGRunRepository.DecideStep(ctx, target.Step, newCommand, persis.StepChange{
		Find: func(ctx context.Context) (_ persis.StepRun, err error) {
			run, err = s.findDecidable(ctx, target, act)
			return run.StepRun, err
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
			act.alone = run.root != nil && run.root.Status.Status.IsTerminal()
			result, err := s.applyTo(ctx, target, run.storageRoot, status, act)
			if errors.Is(err, ErrConflict) {
				return false, nil
			}
			parked = &result
			return true, err
		},
	})
	unreachable, isUnreachable := errors.AsType[rerun.Refusal](err)
	switch {
	case isUnreachable:
		return Result{}, dagrun.DecisionRefusal(unreachable)
	case errors.Is(err, dagrun.ErrCommandPending):
		s.audit(ctx, target, act, false)
		return Result{}, ErrPending
	case errors.Is(err, dagrun.ErrCommandUnsupported) && run.Owner != nil && run.ownerOnWorker():
		return Result{}, dagrun.DecisionRefusal(errHoldWorker)
	case errors.Is(err, dagrun.ErrCommandUnsupported) && run.Owner != nil:
		return Result{}, act.notWaiting(rootRun, ir.Running)
	case errors.Is(err, dagrun.ErrCommandUnsupported):
		return Result{}, act.notWaiting(runKind(target), ir.Running)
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
	resumed := run.Owner == nil || childGoesOn(ctx, run)
	s.audit(ctx, target, act, resumed)
	result := resultOf(node)
	result.Resumed, result.Running = resumed, true
	return result, nil
}

// noteDecision adds to the audit record what the decision left on node.
func (a action) noteDecision(node *ir.Node) {
	if a.audit == AuditPushBack {
		a.details["approval_iteration"] = node.ApprovalIteration
	}
}

// checkCarried returns nil when another action has resumed the DAG-run of target
// together with the action on waiting, the step before it, although its own resume
// failed with err. It returns an ErrConflict when the run went on without the
// action, and err when it has not gone on.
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
		return fmt.Errorf("%w: the DAG-run went on without the action", ErrConflict)
	}
	return nil
}

// decisionAction returns the action of decision on a waiting DAG-run, without
// what it changes.
func decisionAction(decision dagrun.Decision) action {
	act := action{
		audit:     AuditApprove,
		details:   map[string]any{},
		awaits:    "approval",
		decides:   true,
		keeps:     true,
		whenReady: true,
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
		act.keeps, act.whenReady, act.needsRoot = false, false, true
		act.resume = func(*ir.DAGRunStatus, *ir.Node) bool { return true }
	}
	return act
}

// findDecidable returns the DAG-run of target with its settled status, and checks
// that its step can take act.
func (s *Service) findDecidable(ctx context.Context, target Target, act action) (ownedRun, error) {
	run, err := s.findOwned(ctx, target, act.needsRoot)
	if err != nil {
		return run, err
	}
	if !persis.TakesDecisions(run.Status) {
		return run, act.notWaiting(runKind(target), run.Status.Status)
	}
	i := slices.IndexFunc(run.Status.Nodes, func(node *ir.Node) bool { return node.Step.Name == target.Step })
	if i < 0 {
		return run, fmt.Errorf("%w: step %s in DAG-run %s", ErrStepNotFound, target.Step, run.Status.DAGRunID)
	}
	if act.decides && run.Status.Nodes[i].Step.HumanTask != nil {
		// The human-task service checks the answer against the form of the task.
		return run, dagrun.DecisionRefusal(fmt.Sprintf("step %s is a human task; complete it or push it back through the human-task API", target.Step))
	}
	if run, err = s.withOwner(ctx, run); err == nil && run.Owner != nil && run.Owner.Status.Status.IsTerminal() {
		if !act.outlivesRoot {
			return run, act.notWaiting(rootRun, run.Owner.Status.Status)
		}
		run.Owner = nil
	}
	if err != nil {
		return run, err
	}
	return run, s.checkChildRuns(ctx, run, target.Step)
}

// checkChildRuns refuses an action on step of run while the step waits for a child
// run that it called, and names a child run that has neither succeeded nor partially
// succeeded. A dag.enqueue step does not wait for the run that it queued.
func (s *Service) checkChildRuns(ctx context.Context, run ownedRun, step string) error {
	node, err := findNode(run.Status, step)
	if err != nil {
		return err
	}
	if node.Status != ir.NodeWaiting || node.Step.SubDAG == nil || node.Step.ExecutorConfig.Type == ir.ExecutorTypeDAGEnqueue {
		return nil
	}
	for _, child := range node.SubRuns {
		attempt, err := s.DAGRunRepository.FindSubAttempt(ctx, run.storageRoot, child.DAGRunID)
		if err != nil {
			return fmt.Errorf("find child DAG-run %s: %w", child.DAGRunID, err)
		}
		status, err := attempt.ReadStatusUncached(ctx)
		if err != nil {
			return fmt.Errorf("read child DAG-run %s: %w", child.DAGRunID, err)
		}
		if !status.Status.IsSuccess() {
			return dagrun.DecisionRefusal(fmt.Sprintf("step %s waits for its child run %s (status: %s)", step, child.DAGRunID, status.Status))
		}
	}
	return nil
}

// notWaiting refuses the action on a run that cannot take it.
func (a action) notWaiting(run string, status ir.Status) error {
	return dagrun.DecisionRefusal(fmt.Sprintf("%s is not waiting for %s (status: %s)", run, a.awaits, status))
}

// rootRun names the root DAG-run of a sub DAG-run in a refusal.
const rootRun = "root dag-run"

func runKind(target Target) string {
	if target.SubDAGRunID != "" {
		return "sub DAG-run"
	}
	return "dag-run"
}
