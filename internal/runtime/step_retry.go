// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// RetriesChildSteps reports whether a step that calls DAGs can run again to retry
// a step of one of its child runs, with the results of the others.
func RetriesChildSteps(step ir.Step) bool {
	return step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == ""
}

// ChildStepRetry is a retry of a step of a finished child run.
type ChildStepRetry struct {
	dagrun.Command
	// Confirm returns an error unless the retry may start: its answer is saved,
	// the failure is still the latest result of the child, the preconditions of
	// the call are met, and the run does not stop.
	Confirm func(ctx context.Context) error
}

// ChildStepRetrier is an executor that can retry a step of a child run that
// ended while the executor still runs.
type ChildStepRetrier interface {
	// RetryChildStep queues the retry, or returns the reason of its refusal, which
	// is dagrun.RefusedEnded once the executor starts no child anymore. It returns
	// an error when it cannot tell yet.
	RetryChildStep(ctx context.Context, retry ChildStepRetry) (refusal string, err error)
}

var (
	errStepNotEnded     = errors.New("the step has not ended yet")
	errChildRetryUnsafe = errors.New("the failure is no longer the latest result of a running run")
)

type commandRequest struct {
	cmd   dagrun.Command
	reply chan error
}

type queuedStepRetry struct {
	step ir.Step
	dagrun.Command
}

// WithRerun returns the context of a step that runs again as cmd asks, in place
// of what a retry of the whole run asked.
func WithRerun(ctx context.Context, cmd dagrun.Command) context.Context {
	run := runctx.GetContext(ctx)
	run.RetryPath = cmd.RetryPath()
	run.IncludeDownstream = cmd.IncludeDownstream
	run.BypassPreconditions = cmd.BypassPreconditions
	return runctx.WithContext(ctx, run)
}

// inChildRerun reports whether node runs again only to retry a step of its child
// run in a running run.
func inChildRerun(ctx context.Context, node *Node) bool {
	path := runctx.GetContext(ctx).RetryPath
	return path.Live && path.RootStep() == node.Name()
}

// AnswerCommand decides cmd and saves the answer with the status of the run
// before anything runs for it. Calling it again for the same command changes
// nothing. An error means that cmd has no saved answer: it is
// dagrun.ErrStepsEnded once no step of the run can start anymore.
func (r *Runner) AnswerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command) error {
	if cmd.Reruns() && cmd.Target.InChild() {
		if answered, err := r.answerChildRerun(ctx, plan, cmd); answered || err != nil {
			return err
		}
	}
	if plan.IsFinished() {
		return dagrun.ErrStepsEnded
	}
	r.mu.RLock()
	done := r.stepsDone
	r.mu.RUnlock()
	req := commandRequest{cmd: cmd, reply: make(chan error, 1)}
	select {
	case r.commands <- req:
		return <-req.reply
	case <-done:
		return dagrun.ErrStepsEnded
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Answers returns the answers to the latest commands.
func (r *Runner) Answers() []ir.CommandAnswer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.answers
}

func (r *Runner) isAnswered(cmd dagrun.Command) bool {
	return dagrun.Answered(r.Answers(), cmd)
}

// saveAnswer saves the answer to cmd, which is refused for reason unless that is
// empty. An answer that is not saved is no answer.
func (r *Runner) saveAnswer(ctx context.Context, cmd dagrun.Command, reason, blocker string) error {
	answer := ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandApplied, Reason: reason, Blocker: blocker}
	if reason != "" {
		answer.Verdict = ir.CommandRefused
	}
	r.mu.Lock()
	previous := r.answers
	r.answers = dagrun.AddAnswer(previous, answer)
	r.mu.Unlock()
	logger.Info(ctx, "Command answered", tag.Step(cmd.Target.Step), slog.String("verdict", string(answer.Verdict)), tag.Reason(reason))
	err := r.saveStatus(ctx)
	if err != nil {
		r.mu.Lock()
		r.answers = previous
		r.mu.Unlock()
	}
	return err
}

// answerChildRerun hands cmd, for a step of an ended child run, to the call above
// it while that still runs. Otherwise it does not answer cmd, since a call that has
// ended needs its next execution, which only the graph loop can start.
func (r *Runner) answerChildRerun(ctx context.Context, plan *Plan, cmd dagrun.Command) (answered bool, err error) {
	node := plan.GetNodeByName(cmd.Target.OwnStep())
	if node == nil || r.isAnswered(cmd) {
		return false, nil
	}
	retrier := node.runningChildRetrier()
	if retrier == nil {
		return false, nil
	}
	refusal, blocker, err := r.childRefusal(ctx, cmd.Target)
	if err != nil {
		return false, err
	}
	if r.stopRequested(ctx, plan) {
		refusal, blocker = dagrun.RefusedStopping, ""
	}
	if refusal != "" {
		return true, r.saveAnswer(ctx, cmd, refusal, blocker)
	}
	saved := make(chan struct{})
	defer close(saved)
	var saveErr error
	met := cmd.BypassPreconditions
	confirm := func(ctx context.Context) error {
		select {
		case <-saved:
		case <-ctx.Done():
			return ctx.Err()
		}
		if saveErr != nil {
			return saveErr
		}
		if !met {
			err, readErr := evalPreconditions(ctx, node, plan.routes(node), r.scriptedPrecondition(ctx, node))
			if err := errors.Join(err, readErr); err != nil {
				return err
			}
			met = true
		}
		if refusal, _, err := r.childRefusal(ctx, cmd.Target); err != nil || refusal != "" || r.stopRequested(ctx, plan) {
			return errors.Join(errChildRetryUnsafe, err)
		}
		return nil
	}
	refusal, saveErr = retrier.RetryChildStep(ctx, ChildStepRetry{Command: cmd, Confirm: confirm})
	if saveErr != nil || refusal == dagrun.RefusedEnded {
		return false, saveErr
	}
	saveErr = r.saveAnswer(ctx, cmd, refusal, "")
	return true, saveErr
}

// runningChildRetrier returns the running command of the node when it can
// retry steps of its child runs, or nil.
func (n *Node) runningChildRetrier() ChildStepRetrier {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.cmdReturned || !RetriesChildSteps(n.Step()) {
		return nil
	}
	retrier, _ := n.cmd.(ChildStepRetrier)
	return retrier
}

// stopRequested reports whether the run stops, also when only the store
// recorded the stop so far. When the store cannot be read, the poll for a stop
// still finds it later.
func (r *Runner) stopRequested(ctx context.Context, plan *Plan) bool {
	if r.isCanceled() || plan.isCancelRequested() {
		return true
	}
	if r.checkAttemptStop == nil {
		return false
	}
	stopped, err := r.checkAttemptStop(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to check for a stop before a step retry", tag.Error(err))
	}
	return stopped
}

// RerunRefusal tells why the failed step of target, or the call above it, cannot
// run again while its run is running, with the step that is in the way if one is.
// The reason is empty when it can.
func (p *Plan) RerunRefusal(ctx context.Context, target dagrun.Target) (reason, blocker string) {
	node := p.GetNodeByName(target.OwnStep())
	switch {
	case node == nil || !target.InChild() && node.Status() != ir.NodeFailed:
		return dagrun.RefusedStale, ""
	case p.IsAgent() || node.Step().HumanTask != nil || node.State().Build != nil ||
		target.InChild() && !RetriesChildSteps(node.Step()):
		return dagrun.RefusedUnsupported, ""
	case node.Status() == ir.NodeNotStarted:
		return dagrun.RefusedQueued, node.Name()
	}
	if blocker := p.UsedBy(ctx, node.Name()); blocker != "" {
		return dagrun.RefusedConsumed, blocker
	}
	return "", ""
}

// UsedBy returns the name of the first later step that used the result of a
// step, or "" when none did.
func (p *Plan) UsedBy(ctx context.Context, stepName string) string {
	return p.runGraph(ctx).usedBy(p.GetNodeByName(stepName).id)
}

// answerCommand answers cmd and returns the step that it queues, if any. Only
// the graph loop calls it.
func (r *Runner) answerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command, queued map[*Node]*queuedStepRetry, enqueue func(*Node)) (*Node, error) {
	if r.isAnswered(cmd) {
		return nil, r.saveStatus(ctx)
	}
	node, inChild := plan.GetNodeByName(cmd.Target.OwnStep()), cmd.Target.InChild()
	var refusal, blocker string
	if inChild {
		// Only this loop can start a call that has ended, so what the child runs
		// show now holds until it does.
		var err error
		if refusal, blocker, err = r.childRefusal(ctx, cmd.Target); err != nil {
			return nil, err
		}
	}
	switch {
	case r.isCanceled() || plan.isCancelRequested() || ctx.Err() != nil:
		refusal, blocker = dagrun.RefusedStopping, ""
	case !cmd.Reruns():
		refusal = dagrun.RefusedUnsupported
	case refusal != "":
	case node == nil || !inChild && cmd.Target.Failure != ir.FailureID(r.attemptID, node.State().Epoch):
		refusal = dagrun.RefusedStale
	case queued[node] != nil && !inChild:
		refusal = dagrun.RefusedQueued
	case (inChild && node.Status() != ir.NodeNotStarted || node.Status() == ir.NodeFailed) &&
		plan.runGraph(ctx).state[node.id].outcome == outcomeNone:
		return nil, errStepNotEnded
	default:
		refusal, blocker = plan.RerunRefusal(ctx, cmd.Target)
	}
	if refusal != "" {
		return nil, r.saveAnswer(ctx, cmd, refusal, blocker)
	}

	// Only the scheduling state changes until the step gets its slot.
	queued[node] = &queuedStepRetry{step: declaredStep(ctx, node.Name(), node), Command: cmd}
	plan.runGraph(ctx).requeue(node.id)
	plan.mu.Lock()
	node.retryOf = node.Status()
	node.SetStatus(ir.NodeNotStarted)
	plan.mu.Unlock()
	if err := r.saveAnswer(ctx, cmd, "", ""); err != nil {
		delete(queued, node)
		r.dropStepRetry(ctx, plan, node, enqueue)
		return nil, err
	}
	return node, nil
}

// dropStepRetry ends a queued retry that did not start. It gives node back its
// earlier end, which decides the steps after it like any other.
func (r *Runner) dropStepRetry(ctx context.Context, plan *Plan, node *Node, enqueue func(*Node)) {
	plan.mu.Lock()
	node.SetStatus(node.retryOf)
	node.retryOf = ir.NodeNotStarted
	plan.mu.Unlock()
	r.processCompletedNode(ctx, plan, node, enqueue)
}

// startStepRetry starts the next execution of node: it resets node and the steps
// that its failure blocked, and marks node as running. When the run stops or its
// time is up, it changes nothing and returns false.
func (r *Runner) startStepRetry(ctx context.Context, plan *Plan, node *Node, retry *queuedStepRetry) bool {
	if r.stopRequested(ctx, plan) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if r.canceled != 0 || plan.cancelRequested || ctx.Err() != nil {
		return false
	}
	// The steps after node wait again, or stay blocked by another step, only
	// once node actually gets its slot. They lose what an earlier attempt left on
	// them, such as a waiver of their preconditions.
	graph, inChild := plan.runGraph(ctx), retry.Target.InChild()
	graph.start(node.id)
	for _, id := range graph.downstream(node.id) {
		next, state := plan.nodeByID[id], graph.state[id]
		if state.kept {
			continue
		}
		if next.Status() != ir.NodeNotStarted {
			resetStepRetryNode(next, next.Step(), false)
		}
		next.SetBypassPreconditions(retry.IncludeDownstream && retry.BypassPreconditions && !inChild)
		next.showBlocked(state)
	}
	r.countEnd(node.retryOf, -1)
	r.forgetNodeError(node)
	node.retryOf = ir.NodeNotStarted
	previous := node.State()
	// The step reads its fields again, against the current environment.
	node.SetStep(retry.step)
	resetStepRetryNode(node, retry.step, false)
	node.cmdEvaluated.Store(false)
	node.setRepeatCheck(nil)
	node.start(inChild)
	node.setEpoch(max(previous.Epoch, 1) + 1)
	if !inChild {
		// The call that retries a child run takes this time as a sign that its
		// retry_policy started the attempt.
		node.SetRetriedAt(previous.RetriedAt)
	}
	node.SetBypassPreconditions(retry.BypassPreconditions)
	node.mu.Lock()
	if filepath.Dir(previous.Stdout) == r.logDir {
		node.retryLog = strings.TrimSuffix(previous.Stdout, filepath.Ext(previous.Stdout))
	}
	node.continueOnStart = -1
	node.cmd = nil
	node.cmdReturned = false
	node.done.Store(false)
	node.mu.Unlock()
	return true
}
