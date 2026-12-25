// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	// stepChangeTimeout is how long ChangeStep tries. It covers a lost bell, after
	// which the run looks at its control log every five seconds.
	stepChangeTimeout = 7 * time.Second
	// stepChangeInterval is the time between two tries.
	stepChangeInterval = 50 * time.Millisecond
)

// StepRun is the latest attempt of a DAG-run that holds a step.
type StepRun struct {
	RetryPathRun
	// Owner is the run above it that changes the step in its place, and Path the
	// calls from there down to it. Owner is nil when the run needs no other.
	Owner *RetryPathRun
	Path  []dagrun.RetryHop
}

// StepChange changes a step of a DAG-run that can park, or continue, at any time.
type StepChange struct {
	// Find returns the run that holds the step.
	Find func(ctx context.Context) (StepRun, error)
	// Command returns the command that changes the step of run.
	Command func(run StepRun) (dagrun.Command, error)
	// Ring makes the process of a running run read its control log.
	Ring func(ctx context.Context, run ir.DAGRunRef) error
	// Parked applies cmd to the waiting run of status. It returns false when the
	// run has changed since.
	Parked func(status *ir.DAGRunStatus, cmd dagrun.Command) (done bool, err error)
}

// ChangeStep applies c with the owner of the run: a running run does it itself,
// or for a run below it that waits. When both wait, the caller changes the run. It
// tries again when that changes meanwhile. The error is a *dagrun.RefusedError,
// dagrun.ErrCommandPending, when the run can still apply the change,
// dagrun.ErrCommandUnsupported, or one of c.
func (r *DAGRunRepository) ChangeStep(ctx context.Context, c StepChange) error {
	// A caller that leaves must not hide whether the run took the command.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepChangeTimeout)
	defer cancel()
	var refused *dagrun.RefusedError
	for {
		run, err := c.Find(ctx)
		if err != nil {
			if refused != nil && ctx.Err() != nil {
				return refused
			}
			return err
		}
		cmd, err := c.Command(run)
		if err != nil {
			return err
		}
		owner := run.RetryPathRun
		if run.Owner != nil {
			owner = *run.Owner
		}
		interval := stepChangeInterval
		refused = &dagrun.RefusedError{Reason: dagrun.RefusedQueued}
		switch owner.Status.Status { //nolint:exhaustive // Any other run is about to run or wait.
		case ir.Waiting:
			if done, err := c.Parked(run.Status, cmd); done || err != nil {
				return err
			}
			refused.Reason = dagrun.RefusedStale
		case ir.Running:
			answer, err := r.SubmitStepCommand(ctx, owner.Attempt, cmd, func() error { return c.Ring(ctx, owner.Status.DAGRun()) })
			switch {
			case answer.Verdict != ir.CommandApplied && run.Owner != nil && isAnswered(ctx, run.Attempt, cmd):
				// The owner changed the run, but could not save its own answer.
				return nil
			case errors.Is(err, dagrun.ErrStepsEnded):
				// A run that waits next still runs its on_wait handler.
				answer.Reason = dagrun.RefusedEnded
			case err != nil:
				return err
			case answer.Verdict == ir.CommandApplied:
				return nil
			}
			refused.Reason, refused.Blocker = answer.Reason, answer.Blocker
			if answer.Reason == dagrun.RefusedQueued {
				// The call above the run waits for a slot, which can take long.
				interval = ringInterval
			} else if !slices.Contains([]string{dagrun.RefusedEnded, dagrun.RefusedWaiting, dagrun.RefusedStale}, answer.Reason) {
				return refused
			}
		}
		select {
		case <-time.After(interval):
		case <-ctx.Done():
			return refused
		}
	}
}

// isAnswered reports whether attempt holds the answer to cmd. It reads the attempt
// also after the end of ctx.
func isAnswered(ctx context.Context, attempt dagrun.Attempt, cmd dagrun.Command) bool {
	status, err := attempt.ReadStatusUncached(context.WithoutCancel(ctx))
	return err == nil && dagrun.Answered(status.Answers, cmd)
}

// StepDecision is a decision of a person about a step that waits for them.
type StepDecision struct {
	dagrun.Decision
	Step  string
	Actor string
	At    time.Time
}

// DecideStep applies d as ChangeStep does with c, which needs no Command, and
// returns the status that d leaves. It decides only the execution of the step that
// waits at the first look. The error is a dagrun.DecisionRefusal when the step
// cannot be decided.
func (r *DAGRunRepository) DecideStep(ctx context.Context, d StepDecision, c StepChange) (decided *ir.DAGRunStatus, err error) {
	var first *ir.Node
	c.Command = func(run StepRun) (dagrun.Command, error) {
		status := run.Status
		node, err := status.NodeByName(d.Step)
		if err != nil {
			return dagrun.Command{}, err
		}
		if first == nil {
			first = node
		} else if !dagrun.SameExecution(node, first) {
			return dagrun.Command{}, dagrun.DecisionRefusal(fmt.Sprintf("step %s has changed since", d.Step))
		}
		target := dagrun.Target{
			Path: run.Path, Step: d.Step, Failure: ir.FailureID(status.AttemptID, node.Epoch), Iteration: node.ApprovalIteration,
		}
		cmd, err := dagrun.NewDecisionCommand(target, d.Decision, d.Actor, d.At)
		if err != nil {
			return dagrun.Command{}, err
		}
		// The owner only tells that it refuses. The reason is in the status.
		decided, err = cmd.Preview(status)
		return cmd, err
	}
	err = r.ChangeStep(ctx, c)
	if refused, ok := errors.AsType[*dagrun.RefusedError](err); ok {
		err = decisionRefusal(d.Step, refused)
	}
	return decided, err
}

func decisionRefusal(step string, refused *dagrun.RefusedError) error {
	switch refused.Reason {
	case dagrun.RefusedQueued:
		if refused.Blocker != "" {
			return dagrun.DecisionRefusal(fmt.Sprintf(
				"step %s, which calls the run, waits to run again, such as for a free slot; decide the step once it has started", refused.Blocker))
		}
		return dagrun.DecisionRefusal("the run is queued; decide the step once the run runs or waits again")
	case dagrun.RefusedStopping:
		return dagrun.DecisionRefusal("the run was told to stop")
	case dagrun.RefusedUnsupported:
		if refused.Blocker == "" {
			return dagrun.ErrCommandUnsupported
		}
		return dagrun.DecisionRefusal(fmt.Sprintf(
			"step %s cannot be pushed back while the run is running, because step %s is a build step; push it back once the run waits", step, refused.Blocker))
	}
	return dagrun.DecisionRefusal("the run is changing; try again in a moment")
}

// TakesDecisions reports whether a step of a run with status can be decided, now
// or once the run has left its queue.
func TakesDecisions(status *ir.DAGRunStatus) bool {
	switch status.Status {
	case ir.Waiting, ir.Queued, ir.NotStarted:
		return true
	case ir.Running:
		return !dispatch.IsRemoteWorkerID(status.WorkerID) &&
			!slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Step.Name == ir.AgentStepName })
	case ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected:
	}
	return false
}
