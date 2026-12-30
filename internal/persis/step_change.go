// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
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
	// Ring makes the process of a running run read its control log, which holds cmd.
	Ring func(ctx context.Context, run *ir.DAGRunStatus, cmd dagrun.Command) error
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
			answer, err := r.SubmitStepCommand(ctx, owner.Attempt, cmd, func() error { return c.Ring(ctx, owner.Status, cmd) })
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

// StepCommand returns the command that decides the execution of a step that target
// names, or that gives it a message or an answer.
type StepCommand func(target dagrun.Target) (dagrun.Command, error)

// DecideStep applies the command of newCommand to step as ChangeStep does with c,
// which needs no Command, and returns the status that the command leaves. It changes
// only the execution of the step that waits at the first look. A push back also
// ends the replaced child runs that wait. The error is a
// dagrun.DecisionRefusal when the run cannot take the command now, or tells why the
// step cannot.
func (r *DAGRunRepository) DecideStep(ctx context.Context, step string, newCommand StepCommand, c StepChange) (decided *ir.DAGRunStatus, err error) {
	var first *ir.Node
	pushesBack := false
	c.Command = func(run StepRun) (dagrun.Command, error) {
		status := run.Status
		node, err := status.NodeByName(step)
		if err != nil {
			return dagrun.Command{}, err
		}
		if first == nil {
			first = node
		} else if !dagrun.SameExecution(node, first) {
			return dagrun.Command{}, dagrun.DecisionRefusal(fmt.Sprintf("step %s has changed since", step))
		}
		target := dagrun.Target{
			Path: run.Path, Step: step, Failure: ir.FailureID(status.AttemptID, node.Epoch), Iteration: node.ApprovalIteration,
		}
		if session := node.AgentSession; session != nil {
			target.Session = &ir.AgentSession{
				Provider: session.Provider, SessionID: session.SessionID, Directory: session.Directory,
				OwnerWorkerID: session.OwnerWorkerID, HostInstanceID: session.HostInstanceID,
			}
			if target.InChild() {
				target.SessionDAGName = status.Name
			}
			// A pause from an older worker shares its deadline with the question.
			onHost := session.Provider == browserhost.AgentProvider || session.Provider == computerhost.AgentProvider
			if expiry := session.LastExpiry(); onHost && expiry != "" {
				target.Session.Interactions = []ir.AgentInteraction{{ExpiresAt: expiry}}
			}
		}
		cmd, err := newCommand(target)
		if err != nil {
			return dagrun.Command{}, err
		}
		pushesBack = cmd.Decision != nil && cmd.Decision.Outcome == dagrun.OutcomePushedBack
		// The owner only tells that it refuses. The reason is in the status.
		decided, err = cmd.Preview(status)
		return cmd, err
	}
	err = r.ChangeStep(ctx, c)
	if refused, ok := errors.AsType[*dagrun.RefusedError](err); ok {
		err = decisionRefusal(step, refused)
	}
	if err == nil && pushesBack {
		r.abortReplacedSubRuns(context.WithoutCancel(ctx), decided)
	}
	return decided, err
}

func decisionRefusal(step string, refused *dagrun.RefusedError) error {
	switch refused.Reason {
	case dagrun.RefusedQueued:
		if refused.Blocker != "" {
			return dagrun.DecisionRefusal(fmt.Sprintf(
				"step %s, which calls the run, waits to run again, such as for a free slot; try again once it has started", refused.Blocker))
		}
		return dagrun.DecisionRefusal("the run is queued; try again once it runs or waits")
	case dagrun.RefusedStopping:
		return dagrun.DecisionRefusal("the run was told to stop")
	case dagrun.RefusedAgentHost:
		return dagrun.DecisionRefusal("The run cannot reach the agent session now, as when its OpenCode server was started again. Try again, at the latest when the running steps of the run have finished.")
	case dagrun.RefusedAgentSession:
		return dagrun.DecisionRefusal("The agent session is gone. Restart it to run the step again.")
	case dagrun.RefusedAgentWorker:
		return dagrun.DecisionRefusal("The agent session is on another host than the run that would continue it, so it takes an answer only once the root run waits too. A restart is possible now.")
	case dagrun.RefusedUnsupported:
		if refused.Blocker == "" {
			return dagrun.ErrCommandUnsupported
		}
		return dagrun.DecisionRefusal(fmt.Sprintf(
			"step %s cannot run again while the run is running, because step %s is a build step; try again once the run waits", step, refused.Blocker))
	}
	return dagrun.DecisionRefusal("the run is changing; try again in a moment")
}

// TakesDecisions reports whether a step of a run with status can be decided, or
// take a message, now or once the run has left its queue.
func TakesDecisions(status *ir.DAGRunStatus) bool {
	switch status.Status {
	case ir.Waiting, ir.Queued, ir.NotStarted:
		return true
	case ir.Running:
		return !slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Step.Name == ir.AgentStepName })
	case ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected:
	}
	return false
}
