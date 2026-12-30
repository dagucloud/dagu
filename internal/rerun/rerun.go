// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package rerun retries failed steps of a run that is still running or gives them
// another result, continues child runs that wait below one, and tells what a stored
// run could run next.
package rerun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/transform"
)

// answerTimeout is how long Submit waits for the answer of the run. It covers a
// lost bell, after which the run looks at its control log every five seconds.
const answerTimeout = 7 * time.Second

// endInterval is how long Submit waits before it looks again at a run that ended
// while it had the command.
const endInterval = 100 * time.Millisecond

var (
	// ErrRunEnded reports that the root run is not running anymore, so that a
	// retry starts a new attempt of it.
	ErrRunEnded = errors.New("the DAG-run is not running")
	// ErrPending reports that the run has not answered in time. It can still
	// change the step.
	ErrPending = errors.New("the run has not answered yet and may still change the step, so check it before trying again")
)

// Refusal is the reason why a step is not changed, in one sentence for a person.
type Refusal string

func (r Refusal) Error() string { return string(r) }

const (
	// ErrRetried reports a failure that is not the latest result of its step.
	ErrRetried = Refusal("This failure was already retried.")
	// ErrReplaced reports a child run that a push back or a retry of an earlier
	// step replaced, or one below it.
	ErrReplaced = Refusal("A push back or a retry of an earlier step replaced this child run with a new one, so its steps cannot change or run again.")

	refusedNotFailed  = Refusal("Only a failed step can be retried or set by hand while its run is running.")
	refusedChildEnded = Refusal("The child run has ended, so its steps can be retried once the root run ends.")
	refusedNoPath     = Refusal("A step of this child run cannot be changed on its own.")
	refusedStepsEnded = Refusal("All steps of the run have ended, so they cannot be changed until the run itself ends.")
	refusedOldOwner   = Refusal("An older version of Dagu started the run, so its steps can be changed once it ends.")
	refusedOldWorker  = Refusal("The worker of the run or a coordinator runs an older version of Dagu, so its steps can be changed once it ends.")

	refusedNoFailure   = Refusal("Setting the status of a failed step needs its failureId while its run is running.")
	refusedResult      = Refusal("While its run is running, a failed step can only be set to succeeded, partially succeeded, or skipped.")
	refusedChildResult = Refusal("The child run is not running, so its steps can be set by hand once the root run ends.")
	refusedRouter      = Refusal("This router failed to choose its next steps, so it cannot be set by hand while its run is running.")

	refusedCall = Refusal("While the root run is running, only a plain or parallel call can continue a child run that waits. Try again once the root run waits too.")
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
		return "Steps of this type can be changed once the run ends."
	}
}

// Request names a failed step to retry, or to give another result.
type Request struct {
	Root ir.DAGRunRef
	// ChildRunID is the child run that holds the step, or empty for a step of
	// the root run.
	ChildRunID string
	Step       string
	// Failure is the ir.FailureID to retry or to replace. A retry without one is of
	// the current failure.
	Failure string
	Actor   string
	dagrun.RerunOptions
	// Result replaces the failure. The step is retried without one.
	Result *dagrun.StepResult
}

func (r Request) command(target dagrun.Target) (dagrun.Command, error) {
	if r.Result != nil {
		return dagrun.NewResultCommand(target, *r.Result, r.Actor, time.Now())
	}
	return dagrun.NewRerunCommand(target, r.RerunOptions, r.Actor, time.Now())
}

// Submit changes a failed step as req asks while its root run is running, and
// returns once the run has accepted the change. It returns a Refusal when the step is
// not changed, ErrRunEnded, or ErrPending.
func Submit(ctx context.Context, runs *persis.DAGRunRepository, mgr runtime.Manager, req Request) error {
	// A caller that leaves must not hide whether the run accepted the change.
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
		failure := run.FailureID(node)
		switch {
		case failure == "" && (req.Failure == "" || node.Status.IsDone() && req.Failure == ir.FailureID(run.AttemptID, node.Epoch)):
			return refusedNotFailed
		case req.Failure == "" && req.Result != nil:
			return refusedNoFailure
		case req.Failure == "":
			req.Failure = failure
		case req.Failure != failure:
			return ErrRetried
		}
		owner, target := runChain.runs[runChain.owner()], runChain.target(node)
		switch {
		case req.Result == nil:
		case target.InChild():
			return refusedChildResult
		case !req.Result.Replaces():
			return refusedResult
		case node.Step.Router != nil:
			return refusedRouter // The steps that it lists would read its value again, and stop the run.
		}
		// A call that waits to run again takes no other child until it starts, which
		// can be before its status shows it. Only the owner knows.
		call, err := owner.Status.NodeByName(target.OwnStep())
		callQueued := err == nil && target.InChild() && call.RetryQueued
		refused := runChain.refusals(ctx)[node.Step.Name]
		if refused.NeedsDownstream && req.IncludeDownstream {
			refused.Refusal = "" // The later steps run again.
		}
		if refused.Refusal != "" && !callQueued {
			return refused.Refusal
		}

		cmd, err := req.command(target)
		if err != nil {
			return err
		}
		if target.InChild() && dispatch.IsRemoteWorkerID(run.WorkerID) {
			// The child run can go to a worker again, and an older coordinator would not
			// pass on that the steps that the failure blocked follow.
			switch err := mgr.RingRun(ctx, run, cmd); {
			case errors.Is(err, dagrun.ErrCommandUnsupported):
				return refusedOldWorker
			case err != nil:
				return err
			}
		}
		answer, err := runs.SubmitStepCommand(ctx, owner.Attempt, cmd, func() error {
			return mgr.RingRun(ctx, owner.Status, cmd)
		})
		switch {
		case errors.Is(err, dagrun.ErrCommandUnsupported) && dispatch.IsRemoteWorkerID(owner.Status.WorkerID):
			return refusedOldWorker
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
		case answer.Reason == dagrun.RefusedUnsupported && !callQueued && target.InChild() && dispatch.IsRemoteWorkerID(owner.Status.WorkerID):
			return refusedOldWorker // The checks above leave no other reason for it.
		case answer.Reason == dagrun.RefusedUnsupported && cmd.SetsResult() && dispatch.IsRemoteWorkerID(owner.Status.WorkerID):
			return refusedOldWorker // It does not know the result in the command.
		case answer.Reason == dagrun.RefusedUnsupported && cmd.SetsResult():
			return refusedOldOwner
		case answer.Reason != dagrun.RefusedEnded:
			return refusal(answer.Reason, answer.Blocker)
		}
		// The run ended meanwhile, or the child run runs again, so another run or a
		// new attempt takes the command.
		select {
		case <-time.After(endInterval):
		case <-ctx.Done():
			return refusal(answer.Reason, answer.Blocker)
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
	if errors.Is(err, dagrun.ErrReplacedRun) {
		return chain{}, ErrReplaced
	}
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

// StepRefusal tells why a failed step cannot be retried while its root run is
// running.
type StepRefusal struct {
	Refusal Refusal
	// NeedsDownstream reports that Refusal is only for a retry without
	// includeDownstream: a later step used the result, and such a retry runs it
	// again too.
	NeedsDownstream bool
}

// refusals returns why failed steps of the last run cannot be retried, by step
// name.
func (c chain) refusals(ctx context.Context) map[string]StepRefusal {
	var views []*runView
	for _, run := range c.runs[c.owner():] {
		views = append(views, viewOf(run.Status))
	}
	refusals := make(map[string]StepRefusal)
	for _, node := range c.last().Nodes {
		if node.Status != ir.NodeFailed {
			continue
		}
		target := c.target(node)
		refused := StepRefusal{Refusal: views[0].refusal(ctx, target)}
		if refused.Refusal == "" {
			switch reason, blocker := childRefusal(ctx, target, views[1:], true); reason {
			case "":
			case dagrun.RefusedConsumed:
				refused.Refusal = refusal(reason, blocker) + " Retry with the downstream steps to run them again too."
				refused.NeedsDownstream = true
			default:
				refused.Refusal = refusal(reason, blocker)
			}
		}
		if refused.Refusal != "" {
			refusals[node.Step.Name] = refused
		}
	}
	return refusals
}

// Refusals returns why failed steps of a running run cannot be retried or get another
// result, by step name. A failed step without an entry can.
func Refusals(ctx context.Context, run *ir.DAGRunStatus) map[string]StepRefusal {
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

// continues reports whether a waiting run goes on after cmd, which left it with
// status. It does not once cmd has rejected a step, which ends the run.
func continues(cmd dagrun.Command, status *ir.DAGRunStatus) bool {
	switch {
	case status.Status != ir.Waiting:
		return false
	case cmd.Message != nil:
		return true
	case cmd.Settles() && (cmd.Decision.Outcome == dagrun.OutcomePushedBack || cmd.Decision.Outcome == dagrun.OutcomeSessionRestarted):
		return true
	case cmd.SetsHold():
		node, err := status.NodeByName(cmd.Target.Step)
		return err == nil && node.Hold == nil && CanContinue(status)
	}
	return CanContinue(status)
}

// WaitingChild returns the child run childRunID of root, which is running, with the
// innermost running run above it, which has to continue it when it waits. The error
// is a Refusal when that run cannot.
func WaitingChild(ctx context.Context, runs *persis.DAGRunRepository, root persis.RetryPathRun, childRunID string) (persis.StepRun, error) {
	c, err := findChild(ctx, runs, root, childRunID)
	if errors.Is(err, refusedNoPath) {
		return persis.StepRun{}, refusedCall
	}
	if err != nil {
		return persis.StepRun{}, err
	}
	child := persis.StepRun{RetryPathRun: c.runs[len(c.runs)-1]}
	if child.Status.Status != ir.Waiting {
		return child, nil
	}
	owner := c.runs[c.owner()]
	child.Owner, child.Path = &owner, c.calls[c.owner():]
	var views []*runView
	for _, run := range c.runs[c.owner():] {
		views = append(views, viewOf(run.Status))
	}
	target := dagrun.Target{Path: child.Path}
	plan, err := views[0].plan()
	if err != nil {
		return child, nil // the run decides
	}
	reason, blocker := plan.RerunRefusal(ctx, target)
	if reason == "" {
		reason, blocker = childRefusal(ctx, target, views[1:], false)
	}
	switch reason {
	case dagrun.RefusedUnsupported:
		return child, refusedCall
	case dagrun.RefusedConsumed:
		return child, refusal(reason, blocker)
	}
	return child, nil // any other reason can pass
}

// ChangeChild applies cmd, which changes a step that waits or is held, to the waiting
// child run that holds it. The write that saves the change also saves the answer
// and, when the run continues, makes it the checkpoint of its next attempt. read
// returns the latest status of a child run, and swap changes that unless the run
// has moved on since. goesOn reports that the calls above the child run have to
// take it again: it continues, or cmd ended it. Applying cmd again changes nothing.
func ChangeChild(
	ctx context.Context, cmd dagrun.Command,
	read func(runID string) (*ir.DAGRunStatus, error),
	swap func(status *ir.DAGRunStatus, mutate func(*ir.DAGRunStatus) error) (swapped bool, err error),
) (goesOn bool, reason string, err error) {
	runID := cmd.Target.Path[len(cmd.Target.Path)-1].RunID
	child, err := read(runID)
	if err != nil {
		return false, "", fmt.Errorf("read child DAG-run: %w", err)
	}
	if dagrun.Answered(child.Answers, cmd) {
		return child.Status != ir.Waiting, "", nil
	}
	swapped, err := swap(child, func(latest *ir.DAGRunStatus) error {
		if reason = change(ctx, cmd, latest); reason != "" {
			return &dagrun.RefusedError{Reason: reason}
		}
		latest.Answers = dagrun.AddAnswer(latest.Answers, ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandApplied})
		if continues(cmd, latest) {
			queue.QueueCheckpoint(latest, true)
		}
		goesOn = latest.Status != ir.Waiting
		return nil
	})
	switch {
	case reason != "":
		return false, reason, nil
	case err != nil:
		// A write can fail after the child run holds it, as when only the sync fails.
		if latest, readErr := read(runID); readErr == nil && dagrun.Answered(latest.Answers, cmd) {
			return latest.Status != ir.Waiting, "", nil
		}
		return false, "", fmt.Errorf("change child DAG-run: %w", err)
	case !swapped:
		return false, dagrun.RefusedStale, nil
	}
	return goesOn, "", nil
}

// change applies cmd to its step in the status of a run that waits, or returns why
// it does not.
func change(ctx context.Context, cmd dagrun.Command, status *ir.DAGRunStatus) (reason string) {
	node, err := status.NodeByName(cmd.Target.Step)
	switch {
	case err != nil:
		return dagrun.RefusedStale
	case cmd.SetsHold():
		return cmd.ApplyHold(node)
	case cmd.Target.Failure != ir.FailureID(status.AttemptID, node.Epoch):
		return dagrun.RefusedStale
	}
	if _, err := cmd.Decide(status); err != nil {
		// The sender reads the reason from the status.
		logger.Info(ctx, "Step of a child DAG-run not decided", tag.Step(cmd.Target.Step), tag.Error(err))
		return dagrun.RefusedStale
	}
	return ""
}

// ChildRefusals returns why failed steps of the ended run child cannot be retried
// while root is running, as Refusals does for a running run.
func ChildRefusals(ctx context.Context, runs *persis.DAGRunRepository, root, child *ir.DAGRunStatus) (map[string]StepRefusal, error) {
	runChain, err := findChild(ctx, runs, persis.RetryPathRun{Status: root}, child.DAGRunID)
	if err == nil {
		return runChain.refusals(ctx), nil
	}
	text, unreachable := errors.AsType[Refusal](err)
	if !unreachable {
		return nil, err
	}
	refusals := make(map[string]StepRefusal)
	for _, node := range child.Nodes {
		if node.Status == ir.NodeFailed {
			refusals[node.Step.Name] = StepRefusal{Refusal: text}
		}
	}
	return refusals, nil
}

// ChildRefusal tells why the child runs that lead to the step of cmd keep it from
// running again, or from changing the run that waits there, with the step that is
// in the way if one is. read returns the status of a child run. The reason is empty
// when nothing does. A later step that used the result does not keep back a retry
// with includeDownstream, which runs that step again too.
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
	if !cmd.Reruns() && dagrun.Answered(views[len(views)-1].Answers, cmd) {
		return "", "", nil
	}
	reason, blocker = childRefusal(ctx, target, views, cmd.Reruns())
	if reason == dagrun.RefusedConsumed && cmd.Reruns() && cmd.IncludeDownstream {
		reason, blocker = "", ""
	}
	// The calls down to a run that waits have started already.
	if reason != "" || cmd.BypassPreconditions || !cmd.Reruns() {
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
// preconditions of the calls in them. When reruns is false, it does so for a change
// of the last run, whose own steps it does not look at. A retry is refused for a
// used result only when nothing else refuses it, since includeDownstream lifts that.
func childRefusal(ctx context.Context, target dagrun.Target, runs []*runView, reruns bool) (reason, blocker string) {
	used := ""
	for i, run := range runs {
		inRun := dagrun.Target{Path: target.Path[i+1:], Step: target.Step}
		node, err := run.NodeByName(inRun.OwnStep())
		waits, ended := run.Status == ir.Waiting, run.Status.IsTerminal()
		switch {
		case waits && reruns:
			return dagrun.RefusedWaiting, ""
		case run.Status == ir.Queued:
			return dagrun.RefusedQueued, ""
		case !waits && !ended:
			return dagrun.RefusedEnded, ""
		case ended && (run.RetryDisabled || run.Ephemeral):
			if reruns {
				return dagrun.RefusedEnded, ""
			}
			return dagrun.RefusedUnsupported, ""
		case !reruns && !inRun.InChild():
			if !waits {
				return dagrun.RefusedStale, ""
			}
			return "", ""
		case err != nil || !inRun.InChild() && run.FailureID(node) != target.Failure:
			return dagrun.RefusedStale, ""
		case reruns && node.Build != nil,
			inRun.InChild() && !runtime.RetriesChildSteps(node.Step),
			!inRun.InChild() && (node.Step.Nodes != nil || node.Step.AgentRun != nil || node.Step.HumanTask != nil):
			return dagrun.RefusedUnsupported, ""
		}
		plan, err := run.plan()
		if err != nil || plan.IsAgent() {
			return dagrun.RefusedUnsupported, ""
		}
		if used == "" {
			used = plan.UsedBy(ctx, node.Step.Name)
		}
		if used != "" && !reruns {
			return dagrun.RefusedConsumed, used
		}
	}
	if used != "" {
		return dagrun.RefusedConsumed, used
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
