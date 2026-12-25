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

// StepChange changes a step of a DAG-run that can park, or continue, at any time.
type StepChange struct {
	// Find returns the latest attempt of the run and its status.
	Find func(ctx context.Context) (dagrun.Attempt, *ir.DAGRunStatus, error)
	// Command returns the command that changes the step of a run with status.
	Command func(status *ir.DAGRunStatus) (dagrun.Command, error)
	// Ring makes the process of a running run read its control log.
	Ring func(ctx context.Context, run ir.DAGRunRef) error
	// Parked applies cmd to the waiting run of status. It returns false when the
	// run has changed since.
	Parked func(status *ir.DAGRunStatus, cmd dagrun.Command) (done bool, err error)
}

// ChangeStep applies c with the owner of the run: a running run does it itself,
// and one that waits is changed by the caller. It tries again when that changes
// meanwhile. The error is a *dagrun.RefusedError, dagrun.ErrCommandPending, when
// the run can still apply the change, dagrun.ErrCommandUnsupported, or one of c.
func (r *DAGRunRepository) ChangeStep(ctx context.Context, c StepChange) error {
	// A caller that leaves must not hide whether the run took the command.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepChangeTimeout)
	defer cancel()
	var refused *dagrun.RefusedError
	for {
		attempt, status, err := c.Find(ctx)
		if err != nil {
			if refused != nil && ctx.Err() != nil {
				return refused
			}
			return err
		}
		cmd, err := c.Command(status)
		if err != nil {
			return err
		}
		refused = &dagrun.RefusedError{Reason: dagrun.RefusedQueued}
		switch status.Status { //nolint:exhaustive // Any other run is about to run or wait.
		case ir.Waiting:
			if done, err := c.Parked(status, cmd); done || err != nil {
				return err
			}
			refused.Reason = dagrun.RefusedStale
		case ir.Running:
			answer, err := r.SubmitStepCommand(ctx, attempt, cmd, func() error { return c.Ring(ctx, status.DAGRun()) })
			switch {
			case errors.Is(err, dagrun.ErrStepsEnded):
				// A run that waits next still runs its on_wait handler.
				answer.Reason = dagrun.RefusedEnded
			case err != nil:
				return err
			case answer.Verdict == ir.CommandApplied:
				return nil
			}
			refused.Reason, refused.Blocker = answer.Reason, answer.Blocker
			if !slices.Contains([]string{dagrun.RefusedEnded, dagrun.RefusedWaiting, dagrun.RefusedStale}, answer.Reason) {
				return refused
			}
		}
		select {
		case <-time.After(stepChangeInterval):
		case <-ctx.Done():
			return refused
		}
	}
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
	c.Command = func(status *ir.DAGRunStatus) (dagrun.Command, error) {
		node, err := status.NodeByName(d.Step)
		if err != nil {
			return dagrun.Command{}, err
		}
		if first == nil {
			first = node
		} else if !dagrun.SameExecution(node, first) {
			return dagrun.Command{}, dagrun.DecisionRefusal(fmt.Sprintf("step %s has changed since", d.Step))
		}
		target := dagrun.Target{Step: d.Step, Failure: ir.FailureID(status.AttemptID, node.Epoch)}
		d.Iteration = first.ApprovalIteration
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
