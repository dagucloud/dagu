// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RetryableChildStep reports whether node failed in a finished local child run
// in a way that the parallel step that called the child can retry. It does not
// tell whether that parallel step still runs.
func RetryableChildStep(child *ir.DAGRunStatus, node *ir.Node) bool {
	finished := child.FinishedAt != "" && (child.Status == ir.Failed || child.Status == ir.PartiallySucceeded)
	if !finished || child.Parent.Zero() || child.AttemptID == "" || child.RetryDisabled || child.Ephemeral ||
		dispatch.IsRemoteWorkerID(child.WorkerID) {
		return false
	}
	step := node.Step
	return node.Status == ir.NodeFailed &&
		step.Nodes == nil &&
		step.AgentRun == nil &&
		step.HumanTask == nil &&
		step.ExecutorConfig.Type != ir.ExecutorTypeAgent
}

// CanRetryInChild reports whether parent runs a parallel step that can retry the
// failed steps of its child run childRunID.
func CanRetryInChild(parent *ir.DAGRunStatus, childRunID string) bool {
	return parent.Status == ir.Running && slices.ContainsFunc(parent.Nodes, func(node *ir.Node) bool {
		return node.Status == ir.NodeRunning && retriesChildSteps(node.Step) &&
			slices.ContainsFunc(node.SubRuns, func(run ir.SubDAGRun) bool { return run.DAGRunID == childRunID })
	})
}

// retriesChildSteps reports whether step is a parallel call that can retry a
// step of a finished child while it runs.
func retriesChildSteps(step ir.Step) bool {
	return step.Parallel != nil && step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == ""
}

// ChildStepRetry is a retry of a step of a finished child run.
type ChildStepRetry struct {
	dagrun.Command
	// Confirm returns an error unless the retry may start: its answer is saved,
	// the failure is still the latest result of the child, and the run does not
	// stop.
	Confirm func(ctx context.Context) error
}

// ChildStepRetrier is an executor that can retry a step of a child run that
// ended while the executor still runs.
type ChildStepRetrier interface {
	// RetryChildStep queues the retry, or returns the reason of its refusal. It
	// returns an error when it cannot tell yet.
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
	dagrun.RerunOptions
}

// AnswerCommand decides cmd and saves the answer with the status of the run
// before anything runs for it. Calling it again for the same command changes
// nothing. An error means that cmd has no saved answer: it is
// dagrun.ErrStepsEnded once no step of the run can start anymore.
func (r *Runner) AnswerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command) error {
	if cmd.Reruns() && cmd.Target.Run != "" {
		return r.answerChildRerun(ctx, plan, cmd)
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

// answerChildRerun asks the running step that called the child run of cmd to
// retry a step of it.
func (r *Runner) answerChildRerun(ctx context.Context, plan *Plan, cmd dagrun.Command) error {
	if r.isAnswered(cmd) {
		return r.saveStatus(ctx)
	}
	latest, err := r.isLatestChildFailure(ctx, cmd.Target)
	if err != nil {
		return err
	}
	saved := make(chan struct{})
	var saveErr error
	confirm := func(ctx context.Context) error {
		select {
		case <-saved:
		case <-ctx.Done():
			return ctx.Err()
		}
		if saveErr != nil {
			return saveErr
		}
		if latest, err := r.isLatestChildFailure(ctx, cmd.Target); err != nil || !latest || r.stopRequested(ctx, plan) {
			return errors.Join(errChildRetryUnsafe, err)
		}
		return nil
	}
	defer close(saved)
	var refusal string
	switch retrier := plan.childRetrier(cmd.Target.Run); {
	case r.stopRequested(ctx, plan):
		refusal = dagrun.RefusedStopping
	case !latest:
		refusal = dagrun.RefusedStale
	case retrier == nil:
		refusal = dagrun.RefusedEnded
	default:
		if refusal, saveErr = retrier.RetryChildStep(ctx, ChildStepRetry{Command: cmd, Confirm: confirm}); saveErr != nil {
			return saveErr
		}
	}
	saveErr = r.saveAnswer(ctx, cmd, refusal, "")
	return saveErr
}

// isLatestChildFailure reports whether the child run of target still ended with
// the failure that target names.
func (r *Runner) isLatestChildFailure(ctx context.Context, target dagrun.Target) (bool, error) {
	child, err := r.childStatus(ctx, target.Run)
	if err != nil {
		return false, fmt.Errorf("read child DAG-run %s: %w", target.Run, err)
	}
	node, err := child.NodeByName(target.Step)
	return err == nil && child.FailureID(node) == target.Failure && RetryableChildStep(child, node), nil
}

// childRetrier returns the running command that called the child run and can
// retry its steps, or nil.
func (p *Plan) childRetrier(childRunID string) ChildStepRetrier {
	for _, node := range p.Nodes() {
		called := slices.ContainsFunc(node.State().SubRuns, func(run SubDAGRun) bool { return run.DAGRunID == childRunID })
		if called && retriesChildSteps(node.Step()) {
			return node.runningChildRetrier()
		}
	}
	return nil
}

// runningChildRetrier returns the running command of the node when it can
// retry steps of its child runs, or nil.
func (n *Node) runningChildRetrier() ChildStepRetrier {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.cmdReturned {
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

// RerunRefusal tells why the failed step cannot run again while its run is
// running, with the later step that used its result if one did. The reason is
// empty when it can.
func (p *Plan) RerunRefusal(ctx context.Context, stepName string) (reason, blocker string) {
	node := p.GetNodeByName(stepName)
	if node == nil || node.Status() != ir.NodeFailed {
		return dagrun.RefusedStale, ""
	}
	if p.IsAgent() || node.Step().HumanTask != nil || node.State().Build != nil {
		return dagrun.RefusedUnsupported, ""
	}
	if blocker := p.runGraph(ctx).usedBy(node.id); blocker != "" {
		return dagrun.RefusedConsumed, blocker
	}
	return "", ""
}

// answerCommand answers cmd and returns the step that it queues, if any. Only
// the graph loop calls it.
func (r *Runner) answerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command, queued map[*Node]*queuedStepRetry, enqueue func(*Node)) (*Node, error) {
	if r.isAnswered(cmd) {
		return nil, r.saveStatus(ctx)
	}
	node := plan.GetNodeByName(cmd.Target.Step)
	var refusal, blocker string
	switch {
	case r.isCanceled() || plan.isCancelRequested() || ctx.Err() != nil:
		refusal = dagrun.RefusedStopping
	case !cmd.Reruns():
		refusal = dagrun.RefusedUnsupported
	case node == nil || cmd.Target.Failure != ir.FailureID(r.attemptID, node.State().Epoch):
		refusal = dagrun.RefusedStale
	case queued[node] != nil:
		refusal = dagrun.RefusedQueued
	case node.Status() == ir.NodeFailed && plan.runGraph(ctx).state[node.id].outcome == outcomeNone:
		return nil, errStepNotEnded
	default:
		refusal, blocker = plan.RerunRefusal(ctx, cmd.Target.Step)
	}
	if refusal != "" {
		return nil, r.saveAnswer(ctx, cmd, refusal, blocker)
	}

	// Only the scheduling state changes until the step gets its slot.
	queued[node] = &queuedStepRetry{step: declaredStep(ctx, node.Name(), node), RerunOptions: cmd.RerunOptions}
	plan.runGraph(ctx).requeue(node.id)
	plan.mu.Lock()
	node.retryPending = true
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
// earlier failure, which decides the steps after it like any other end.
func (r *Runner) dropStepRetry(ctx context.Context, plan *Plan, node *Node, enqueue func(*Node)) {
	plan.mu.Lock()
	node.retryPending = false
	node.SetStatus(ir.NodeFailed)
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
	graph := plan.runGraph(ctx)
	graph.start(node.id)
	for _, id := range graph.downstream(node.id) {
		next, state := plan.nodeByID[id], graph.state[id]
		if state.kept {
			continue
		}
		if next.Status() != ir.NodeNotStarted {
			resetStepRetryNode(next, next.Step(), false)
		}
		next.SetBypassPreconditions(retry.IncludeDownstream && retry.BypassPreconditions)
		next.showBlocked(state)
	}
	r.metrics.failedNodes--
	r.forgetNodeError(node)
	node.retryPending = false
	previous := node.State()
	// The step reads its fields again, against the current environment.
	node.SetStep(retry.step)
	resetStepRetryNode(node, retry.step, false)
	node.cmdEvaluated.Store(false)
	node.setRepeatCheck(nil)
	node.start()
	node.setEpoch(max(previous.Epoch, 1) + 1)
	node.SetRetriedAt(previous.RetriedAt)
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
