// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package rerun retries failed steps of a run that is still running, and tells
// what a stored run could run next.
package rerun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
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

// endInterval is how long Submit waits before it looks again at a run that ended
// while it had the retry.
const endInterval = 100 * time.Millisecond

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
	refusedNoPath     = Refusal("A step of this child run cannot be retried on its own.")
	refusedStepsEnded = Refusal("All steps of the run have ended, so they cannot be retried until the run itself ends.")
	refusedOldOwner   = Refusal("An older version of Dagu started the run, so its steps can be retried once it ends.")
	refusedRemote     = Refusal("The run is on a worker, so its steps can be retried once it ends.")
)

// refusal returns the text for a reason of a refused command, with the step that
// is in the way if one is.
func refusal(reason, blocker string) Refusal {
	switch reason {
	case dagrun.RefusedConsumed:
		return Refusal(fmt.Sprintf("Later step %q already used this result.", blocker))
	case dagrun.RefusedEnded:
		return refusedChildEnded
	case dagrun.RefusedQueued:
		if blocker != "" {
			return Refusal(fmt.Sprintf("Step %q already waits to run again.", blocker))
		}
		return "The step already waits to run again."
	case dagrun.RefusedUnmet:
		return Refusal(fmt.Sprintf("Step %q does not meet its preconditions now. Bypass them to retry anyway.", blocker))
	case dagrun.RefusedUnchecked:
		return Refusal(fmt.Sprintf("The preconditions of step %q cannot be checked while the root run is running. Retry once it ends, or bypass preconditions, which also skips those of the steps after the failed one.", blocker))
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
		runChain, err := find(ctx, runs, mgr, req)
		if err != nil {
			return err
		}
		run := runChain.last()
		node, err := run.NodeByName(req.Step)
		if err != nil {
			return err
		}
		if req.Failure == "" {
			if node.Status != ir.NodeFailed {
				return refusedNotFailed
			}
			req.Failure = run.FailureID(node)
		}
		if req.Failure != run.FailureID(node) {
			return ErrRetried
		}
		owner, target := runChain.runs[runChain.owner()], runChain.target(node)
		// A call that waits to run again takes no other child until it starts, which
		// can be before its status shows it. Only the owner knows.
		call, err := owner.Status.NodeByName(target.OwnStep())
		callQueued := err == nil && target.InChild() && call.RetryQueued
		if text := runChain.refusals(ctx)[node.Step.Name]; text != "" && !callQueued {
			return text
		}

		cmd, err := dagrun.NewRerunCommand(target, req.RerunOptions, req.Actor, time.Now())
		if err != nil {
			return err
		}
		answer, err := runs.SubmitStepCommand(ctx, owner.Attempt, cmd, func() error {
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
		}
		// The run ended meanwhile, or the child run runs again, so another run or a
		// new attempt takes the retry.
		select {
		case <-time.After(endInterval):
		case <-ctx.Done():
			return ErrPending
		}
	}
}

// chain is a root run that is running and the runs below it down to the one that
// holds a failed step, which comes last.
type chain struct {
	runs []persis.RetryPathRun
	// calls[i] is the call in runs[i] that started runs[i+1].
	calls []dagrun.RetryHop
}

// find returns the runs from the root run of req down to the one that holds its
// step.
func find(ctx context.Context, runs *persis.DAGRunRepository, mgr runtime.Manager, req Request) (chain, error) {
	attempt, err := runs.FindAttempt(ctx, req.Root)
	if err != nil {
		return chain{}, err
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return chain{}, err
	}
	status = mgr.ResolveRootStatus(ctx, attempt, status)
	if status.Status != ir.Running {
		return chain{}, ErrRunEnded
	}
	root := persis.RetryPathRun{Attempt: attempt, Status: status}
	if req.ChildRunID == "" {
		return chain{runs: []persis.RetryPathRun{root}}, nil
	}
	return findChild(ctx, runs, root, req.ChildRunID)
}

// findChild returns the runs from root down to a child run. It returns a Refusal
// when no retry can reach the child run, such as one of a step that repeats or of
// a handler.
func findChild(ctx context.Context, runs *persis.DAGRunRepository, root persis.RetryPathRun, childRunID string) (chain, error) {
	path, below, err := runs.ResolveRetryPathFromStatus(ctx, root.Status.DAGRun(), root.Status, childRunID)
	if errors.Is(err, dagrun.ErrInvalidRetryPath) || errors.Is(err, dagrun.ErrRepeatingStepTarget) {
		return chain{}, refusedNoPath
	}
	return chain{runs: append([]persis.RetryPathRun{root}, below...), calls: path.Hops}, err
}

func (c chain) last() *ir.DAGRunStatus {
	return c.runs[len(c.runs)-1].Status
}

// owner returns the index of the innermost running run, which alone can start
// the runs below it again.
func (c chain) owner() int {
	for i := len(c.runs) - 1; i > 0; i-- {
		if c.runs[i].Status.Status == ir.Running {
			return i
		}
	}
	return 0
}

// target returns what the owner has to retry for node, a failed step of the last
// run.
func (c chain) target(node *ir.Node) dagrun.Target {
	return dagrun.Target{Path: c.calls[c.owner():], Step: node.Step.Name, Failure: c.last().FailureID(node)}
}

// refusals returns why failed steps of the last run cannot be retried, by step
// name.
func (c chain) refusals(ctx context.Context) map[string]Refusal {
	var views []*runView
	for _, run := range c.runs[c.owner():] {
		views = append(views, viewOf(run.Status))
	}
	refusals := make(map[string]Refusal)
	for _, node := range c.last().Nodes {
		if node.Status != ir.NodeFailed {
			continue
		}
		target := c.target(node)
		text := views[0].refusal(ctx, target)
		if text == "" {
			if reason, blocker := childRefusal(ctx, target, views[1:]); reason != "" {
				text = refusal(reason, blocker)
			}
		}
		if text != "" {
			refusals[node.Step.Name] = text
		}
	}
	return refusals
}

// Refusals returns why failed steps of a running run cannot be retried, by step
// name. A failed step without an entry can be retried.
func Refusals(ctx context.Context, run *ir.DAGRunStatus) map[string]Refusal {
	return chain{runs: []persis.RetryPathRun{{Status: run}}}.refusals(ctx)
}

// CanContinue reports whether a run that waits has something to do: no step waits
// for a person or is on hold anymore, or a step can start while others wait. A step
// with build inputs, or of an agent DAG, does not count as long as another step
// waits.
func CanContinue(run *ir.DAGRunStatus) bool {
	if !slices.ContainsFunc(run.Nodes, func(node *ir.Node) bool { return node != nil && node.Status.IsWaiting() }) {
		return true
	}
	plan, err := viewOf(run).plan()
	return err == nil && plan.CanStart(context.Background())
}

// ChildRefusals returns why failed steps of the ended run child cannot be retried
// while root is running, as Refusals does for a running run.
func ChildRefusals(ctx context.Context, runs *persis.DAGRunRepository, root, child *ir.DAGRunStatus) (map[string]Refusal, error) {
	runChain, err := findChild(ctx, runs, persis.RetryPathRun{Status: root}, child.DAGRunID)
	if err == nil {
		return runChain.refusals(ctx), nil
	}
	text, unreachable := errors.AsType[Refusal](err)
	if !unreachable {
		return nil, err
	}
	refusals := make(map[string]Refusal)
	for _, node := range child.Nodes {
		if node.Status == ir.NodeFailed {
			refusals[node.Step.Name] = text
		}
	}
	return refusals, nil
}

// ChildRefusal tells why the ended child runs that lead to the step of cmd keep
// it from running again, with the step that is in the way if one is. read returns
// the status of a child run. The reason is empty when the step can.
func ChildRefusal(
	ctx context.Context, cmd dagrun.Command, read func(runID string) (*ir.DAGRunStatus, error),
) (reason, blocker string, err error) {
	target := cmd.Target
	var views []*runView
	for _, call := range target.Path {
		run, err := read(call.RunID)
		if err != nil {
			return "", "", fmt.Errorf("read child DAG-run %s: %w", call.RunID, err)
		}
		views = append(views, viewOf(run))
	}
	reason, blocker = childRefusal(ctx, target, views)
	if reason != "" || cmd.BypassPreconditions {
		return reason, blocker, nil
	}
	for i, call := range target.Path[1:] {
		if plan, err := views[i].plan(); err == nil && plan.IsConditional(call.Step) {
			return dagrun.RefusedUnchecked, call.Step, nil
		}
	}
	return "", "", nil
}

// childRefusal tells the same for runs, which target.Path names, without the
// preconditions of the calls in them.
func childRefusal(ctx context.Context, target dagrun.Target, runs []*runView) (reason, blocker string) {
	for i, run := range runs {
		inRun := dagrun.Target{Path: target.Path[i+1:], Step: target.Step}
		node, err := run.NodeByName(inRun.OwnStep())
		switch {
		case run.Status == ir.Waiting:
			return dagrun.RefusedWaiting, ""
		case run.Status == ir.Queued:
			return dagrun.RefusedQueued, ""
		case !run.Status.IsTerminal() || run.RetryDisabled || run.Ephemeral || dispatch.IsRemoteWorkerID(run.WorkerID):
			return dagrun.RefusedEnded, ""
		case err != nil || !inRun.InChild() && run.FailureID(node) != target.Failure:
			return dagrun.RefusedStale, ""
		case inRun.InChild() && !runtime.RetriesChildSteps(node.Step),
			!inRun.InChild() && (node.Step.Nodes != nil || node.Step.AgentRun != nil || node.Step.HumanTask != nil):
			return dagrun.RefusedUnsupported, ""
		}
		plan, err := run.plan()
		if err != nil || plan.IsAgent() {
			return dagrun.RefusedUnsupported, ""
		}
		if blocker := plan.UsedBy(ctx, node.Step.Name); blocker != "" {
			return dagrun.RefusedConsumed, blocker
		}
	}
	return "", ""
}

// runView is a run as its status shows it.
type runView struct {
	*ir.DAGRunStatus
	plan func() (*runtime.Plan, error)
}

func viewOf(run *ir.DAGRunStatus) *runView {
	return &runView{DAGRunStatus: run, plan: sync.OnceValues(func() (*runtime.Plan, error) {
		nodes := make([]*runtime.Node, 0, len(run.Nodes))
		for _, node := range run.Nodes {
			nodes = append(nodes, transform.ToNode(node))
		}
		return runtime.NewPlanFromNodes(nodes...)
	})}
}

// refusal tells why the running run cannot start the step of target, or the call
// above it, again.
func (v *runView) refusal(ctx context.Context, target dagrun.Target) Refusal {
	node, err := v.NodeByName(target.OwnStep())
	switch {
	case err != nil:
		return ErrRetried
	case dispatch.IsRemoteWorkerID(v.WorkerID):
		return refusedRemote
	case node.RetryQueued && target.InChild():
		return refusal(dagrun.RefusedQueued, node.Step.Name)
	case node.RetryQueued:
		return refusal(dagrun.RefusedQueued, "")
	case !slices.ContainsFunc(v.Nodes, func(n *ir.Node) bool { return n.RetryQueued || !n.Status.IsDone() }):
		return refusedStepsEnded // only its handlers can still run
	}
	plan, err := v.plan()
	if err != nil {
		return "" // the run decides
	}
	if reason, blocker := plan.RerunRefusal(ctx, target); reason != "" {
		return refusal(reason, blocker)
	}
	return ""
}
