// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package rerun retries failed steps of a run that is still running.
package rerun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
)

// answerTimeout is how long Submit waits for the answer of the run. It covers a
// lost bell, after which the run looks at its control log every five seconds.
const answerTimeout = 7 * time.Second

var (
	// ErrRunEnded reports that the root run is not running anymore, so that a
	// retry starts a new attempt of it.
	ErrRunEnded = errors.New("the DAG-run is not running")
	// ErrPending reports that the run has not answered in time. It can still
	// retry the step.
	ErrPending = errors.New("the run has not answered yet and may still retry the step, so check it before trying again")
)

// Refusal is the reason why a step is not retried, in one sentence for a person.
type Refusal string

func (r Refusal) Error() string { return string(r) }

const (
	// ErrRetried reports a failure that is not the latest result of its step.
	ErrRetried = Refusal("This failure was already retried.")

	refusedNotFailed  = Refusal("Only a failed step can be retried while its run is running.")
	refusedChildEnded = Refusal("The child run has ended, so its steps can be retried once the root run ends.")
	refusedStepsEnded = Refusal("All steps of the run have ended, so they cannot be retried until the run itself ends.")
	refusedOldOwner   = Refusal("An older version of Dagu started the run, so its steps can be retried once it ends.")
	refusedRemote     = Refusal("The run is on a worker, so its steps can be retried once it ends.")
)

// refusal returns the text for a reason of a refused command.
func refusal(reason, blocker string) Refusal {
	switch reason {
	case dagrun.RefusedConsumed:
		return Refusal(fmt.Sprintf("Later step %q already used this result.", blocker))
	case dagrun.RefusedQueued:
		return "The step already waits to run again."
	case dagrun.RefusedStale:
		return ErrRetried
	case dagrun.RefusedStopping:
		return "The run is stopping."
	case dagrun.RefusedWaiting:
		return "The run is waiting for a person."
	default:
		return "Steps of this type can be retried once the run ends."
	}
}

// Request names a failed step to retry.
type Request struct {
	Root ir.DAGRunRef
	// ChildRunID is the child run that holds the step, or empty for a step of
	// the root run.
	ChildRunID string
	Step       string
	// Failure is the ir.FailureID to retry, or empty for the current one.
	Failure string
	Actor   string
	dagrun.RerunOptions
}

// Submit retries a failed step while its root run is running, and returns once
// the run has accepted the retry. It returns a Refusal when the step is not
// retried, ErrRunEnded, or ErrPending.
func Submit(ctx context.Context, runs *persis.DAGRunRepository, mgr runtime.Manager, req Request) error {
	// A caller that leaves must not hide whether the run accepted the retry.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	for {
		run, caller, err := find(ctx, runs, mgr, req)
		if err != nil {
			return err
		}
		node, err := run.Status.NodeByName(req.Step)
		if err != nil {
			return err
		}
		if req.Failure == "" {
			if node.Status != ir.NodeFailed {
				return refusedNotFailed
			}
			req.Failure = run.Status.FailureID(node)
		}
		if req.Failure != run.Status.FailureID(node) {
			return ErrRetried
		}
		if text := Refusals(ctx, run.Status, caller.Status)[node.Step.Name]; text != "" {
			return text
		}

		owner, target := run, dagrun.Target{Step: node.Step.Name, Failure: req.Failure}
		if run.Status.Status != ir.Running {
			owner, target.Run = caller, run.Status.DAGRunID
		}
		cmd, err := dagrun.NewRerunCommand(target, req.RerunOptions, req.Actor, time.Now())
		if err != nil {
			return err
		}
		answer, err := runs.SubmitRerun(ctx, owner.Attempt, cmd, func() error {
			return mgr.RingRun(ctx, owner.Status.DAGRun())
		})
		switch {
		case errors.Is(err, dagrun.ErrCommandUnsupported):
			return refusedOldOwner
		case errors.Is(err, dagrun.ErrStepsEnded):
			return refusedStepsEnded
		case errors.Is(err, dagrun.ErrCommandPending):
			return ErrPending
		case err != nil:
			return err
		case answer.Verdict == ir.CommandApplied:
			return nil
		case answer.Reason != dagrun.RefusedEnded:
			return refusal(answer.Reason, answer.Blocker)
		case target.Run != "":
			return refusedChildEnded
		}
		// The run ended meanwhile, so its caller or a new attempt takes the retry.
	}
}

// find returns the run that holds the step of req and the run that called it,
// which is empty for the root run.
func find(ctx context.Context, runs *persis.DAGRunRepository, mgr runtime.Manager, req Request) (run, caller persis.RetryPathRun, err error) {
	attempt, err := runs.FindAttempt(ctx, req.Root)
	if err != nil {
		return run, caller, err
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return run, caller, err
	}
	status = mgr.ResolveRootStatus(ctx, attempt, status)
	if status.Status != ir.Running {
		return run, caller, ErrRunEnded
	}
	run = persis.RetryPathRun{Attempt: attempt, Status: status}
	if req.ChildRunID == "" {
		return run, caller, nil
	}
	_, path, err := runs.ResolveRetryPathFromStatus(ctx, req.Root, status, req.ChildRunID)
	if err != nil {
		return run, caller, err
	}
	for _, child := range path {
		run, caller = child, run
	}
	return run, caller, nil
}

// Refusals returns why failed steps of run cannot be retried while its root run
// is running, by step name. A failed step without an entry can be retried.
// caller is the run that called run, or nil for the root run.
func Refusals(ctx context.Context, run, caller *ir.DAGRunStatus) map[string]Refusal {
	refusals := make(map[string]Refusal)
	var plan *runtime.Plan
	var planErr error
	for _, node := range run.Nodes {
		if node.Status != ir.NodeFailed {
			continue
		}
		text := Refusal("")
		switch {
		case dispatch.IsRemoteWorkerID(run.WorkerID):
			text = refusedRemote
		case run.Status == ir.Waiting:
			text = refusal(dagrun.RefusedWaiting, "")
		case run.Status != ir.Running:
			if caller == nil || dispatch.IsRemoteWorkerID(caller.WorkerID) ||
				!runtime.CanRetryInChild(caller, run.DAGRunID) || !runtime.RetryableChildStep(run, node) {
				text = refusedChildEnded
			}
		case node.RetryQueued:
			text = refusal(dagrun.RefusedQueued, "")
		case !slices.ContainsFunc(run.Nodes, func(n *ir.Node) bool { return n.RetryQueued || !n.Status.IsDone() }):
			text = refusedStepsEnded // only its handlers can still run
		default:
			if plan == nil && planErr == nil {
				plan, planErr = planOf(run)
			}
			if planErr != nil {
				break // the run decides
			}
			if reason, blocker := plan.RerunRefusal(ctx, node.Step.Name); reason != "" {
				text = refusal(reason, blocker)
			}
		}
		if text != "" {
			refusals[node.Step.Name] = text
		}
	}
	return refusals
}

// planOf returns the plan of run as its status shows it.
func planOf(run *ir.DAGRunStatus) (*runtime.Plan, error) {
	nodes := make([]*runtime.Node, 0, len(run.Nodes))
	for _, node := range run.Nodes {
		nodes = append(nodes, transform.ToNode(node))
	}
	return runtime.NewPlanFromNodes(nodes...)
}
