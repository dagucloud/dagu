// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/rerun"
)

const (
	errAgentRunRuns  conflictError = "DAG-run is still running; try again after its running steps finish"
	errAgentRootRuns conflictError = "The root DAG-run is still working. Try again when it finishes."
)

// agentAction is an action on a managed agent session. Its caller audits it.
func agentAction() action {
	return action{
		awaits:       "an answer",
		needsHost:    true,
		outlivesRoot: true,
		resume:       func(*ir.DAGRunStatus, *ir.Node) bool { return true },
	}
}

// AnswerAgent gives answer from by to the managed agent session of the step of target,
// as Send gives a message. A waiting DAG-run resumes when that lets a step run. A sub
// DAG-run whose root has ended resumes alone. agentHost is the dagrun.Command.AgentHost
// of the session.
func (s *Service) AnswerAgent(ctx context.Context, target Target, answer dagrun.AgentAnswer, agentHost string, by Actor) (Result, error) {
	answer.ActorID = by.ID
	at := s.now()
	act := agentAction()
	act.whenReady = true
	// A second answer is refused the same way whether the run goes on or has ended.
	act.check = func(node ir.Node) error { return dagrun.AnswerAgent(&node, answer, by.Name, at) }
	act.resume = func(status *ir.DAGRunStatus, _ *ir.Node) bool { return rerun.CanContinue(status) }
	result, err := s.decide(ctx, target, act, func(target dagrun.Target) (dagrun.Command, error) {
		cmd, err := dagrun.NewAnswerCommand(target, answer, by.Name, at)
		cmd.AgentHost = agentHost
		return cmd, err
	})
	return result, chatError(err)
}

// RestartAgent runs the step of target again from its start, in a new generation of
// its managed agent session. A step that waits restarts as AnswerAgent answers it. One
// that has ended restarts once nothing runs its DAG-run, which goes on from there.
func (s *Service) RestartAgent(ctx context.Context, target Target, agentHost string, by Actor) (Result, error) {
	run, err := s.findOwned(ctx, target, false)
	if err != nil {
		return Result{}, err
	}
	node, err := findNode(run.Status, target.Step)
	if err != nil {
		return Result{}, err
	}
	at := s.now()
	if node.Status.IsDone() {
		return s.reopenAgent(ctx, target, run, at)
	}
	result, err := s.decide(ctx, target, agentAction(), func(target dagrun.Target) (dagrun.Command, error) {
		cmd, err := dagrun.NewDecisionCommand(target, dagrun.Decision{Outcome: dagrun.OutcomeSessionRestarted, ActorID: by.ID}, by.Name, at)
		cmd.AgentHost = agentHost
		return cmd, err
	})
	return result, chatError(err)
}

// reopenAgent restarts the ended step of target in run, together with the steps that
// its end kept from running. It is a retry, and no command: nothing runs run.
func (s *Service) reopenAgent(ctx context.Context, target Target, run ownedRun, at time.Time) (Result, error) {
	if run.Status.Status == ir.Running {
		return Result{}, errAgentRunRuns
	}
	act := agentAction()
	if run.root != nil {
		root, err := pathresume.AwaitRoot(ctx, s.DAGRunRepository, run.storageRoot, run.root.Status, run.Status, s.settleTimeout(), s.pollInterval())
		if err != nil {
			return Result{}, err
		}
		if act.alone = root.Status.IsTerminal(); !act.alone && root.Status != ir.Waiting {
			return Result{}, errAgentRootRuns
		}
	}
	act.apply = func(status *ir.DAGRunStatus, node *ir.Node) error {
		if err := dagrun.RestartAgentSession(node, at); err != nil {
			return err
		}
		dagrun.ReopenBlocked(status, target.Step)
		return nil
	}
	return s.applyTo(ctx, target, run.storageRoot, run.Status, act)
}
