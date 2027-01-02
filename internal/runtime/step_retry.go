// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/agentsession"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
	"github.com/dagucloud/dagu/v3/internal/runctx"
)

// RetriesChildSteps reports whether a step that calls DAGs can run again for a step
// of one of its child runs, with the results of the others.
func RetriesChildSteps(step ir.Step) bool {
	return step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == ""
}

// ChildStepRetry is a command about a step of a child run: a retry when the child
// has finished, or a change when it waits.
type ChildStepRetry struct {
	dagrun.Command
	// Change applies a command that is no retry, as Config.ChangeChild does. The
	// caller makes sure that the child does not start meanwhile.
	Change func(ctx context.Context) (goesOn bool, reason string, err error)
	// Confirm returns an error unless the child may start: the run does not stop, and
	// for a retry, the answer is saved and the failure is still the latest result of
	// the child.
	Confirm func(ctx context.Context) error
}

// ChildStepRetrier is an executor that can run a child run again for one of its
// steps while the executor still runs others.
type ChildStepRetrier interface {
	// RetryChildStep queues the child, unless a change leaves it waiting, or returns
	// the reason of its refusal, which is dagrun.RefusedEnded once the executor
	// starts no child anymore. It returns an error when it cannot tell yet.
	RetryChildStep(ctx context.Context, retry ChildStepRetry) (refusal string, err error)
}

var (
	errStepNotEnded      = errors.New("the step has not ended yet")
	errCommandNotChecked = errors.New("the check for the command is not done yet")
	errNoAgentServer     = errors.New("the run was started without a connection to an agent server")
	errChildRetryUnsafe  = errors.New("the failure is no longer the latest result of a running run")
)

type commandRequest struct {
	cmd   dagrun.Command
	reply chan error
}

// commandCheck is what has to be checked for one command before it is applied: the
// routes and preconditions of a call, or the agent session to go on with.
type commandCheck struct {
	done chan struct{}
	err  error // nil when it passed; set before done is closed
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
	// The calls down to a child run that waits have met their preconditions before.
	run.BypassPreconditions = cmd.BypassPreconditions || !cmd.Reruns()
	run.PersonRetries = cmd.Reruns()
	return runctx.WithContext(ctx, run)
}

// withoutRetryPath returns the context of a step that repeats, or that an agent
// chooses again: only its first execution was about the child run on the path.
func withoutRetryPath(ctx context.Context) context.Context {
	run := runctx.GetContext(ctx)
	run.RetryPath = dagrun.RetryPath{}
	return runctx.WithContext(ctx, run)
}

// inChildRerun reports whether node runs again only for one of its child runs.
func inChildRerun(ctx context.Context, node *Node) bool {
	return runctx.GetContext(ctx).RetryPath.RootStep() == node.Name()
}

// AnswerCommand decides cmd and saves the answer with the status of the run
// before anything runs for it. Calling it again for the same command changes
// nothing. An error means that cmd has no saved answer: it is
// dagrun.ErrStepsEnded once no step of the run can start anymore.
func (r *Runner) AnswerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command) error {
	if plan.IsFinished() {
		return dagrun.ErrStepsEnded
	}
	r.mu.RLock()
	done := r.stepsDone
	r.mu.RUnlock()
	if err := r.checkAgent(ctx, cmd); err != nil {
		select {
		case <-done:
			// The run gets another connection when it resumes.
			return dagrun.ErrStepsEnded
		default:
		}
		if refused, ok := errors.AsType[*dagrun.RefusedError](err); ok {
			return r.saveAnswer(ctx, cmd, refused.Reason, "")
		}
		return err
	}
	if cmd.Target.InChild() {
		if answered, err := r.answerInChild(ctx, plan, cmd); answered || err != nil {
			return err
		}
	}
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
// empty. An answer that is not saved is no answer, unless cmd has changed a child
// run: that holds the answer too, so it stands, and the next status of the run
// saves it.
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
	r.mu.Lock()
	defer r.mu.Unlock()
	switch changedChild := reason == "" && cmd.Target.InChild() && !cmd.Reruns(); {
	case err == nil:
		delete(r.commandChecks, cmd.ID)
	case !changedChild:
		r.answers = previous
	}
	return err
}

// answerInChild refuses cmd, for a step of a child run that has ended or waits, when
// the call above it cannot run again, or hands cmd to that call while it still runs.
// Otherwise it does not answer cmd, since a call that has ended needs its next
// execution, which only the graph loop can start.
func (r *Runner) answerInChild(ctx context.Context, plan *Plan, cmd dagrun.Command) (answered bool, err error) {
	node := plan.GetNodeByName(cmd.Target.OwnStep())
	if node == nil || !RetriesChildSteps(node.Step()) || r.isAnswered(cmd) {
		return false, nil
	}
	refusal, blocker, err := r.childRefusal(ctx, cmd)
	if err != nil {
		return false, err
	}
	if refusal == "" && node.inBackoff.Load() {
		refusal, blocker = dagrun.RefusedQueued, node.Name()
	}
	if refusal == "" && cmd.Reruns() && !cmd.BypassPreconditions && plan.IsConditional(node.Name()) {
		// Decided before the call changes. What is met now counts for the retry,
		// also when it then waits for a slot.
		switch err := r.checkCall(ctx, plan, node, cmd); {
		case errors.Is(err, errCommandNotChecked):
			return false, err
		case errors.Is(err, errConditionInterrupted):
			return false, nil // The steps stop or have ended, which the graph loop tells.
		case err != nil:
			logger.Info(ctx, "Child step not retried", tag.Step(node.Name()), tag.Error(err))
			refusal, blocker = dagrun.RefusedUnmet, node.Name()
		}
	}
	if r.stopRequested(ctx, plan) {
		refusal, blocker = dagrun.RefusedStopping, ""
	}
	if refusal != "" {
		return true, r.saveAnswer(ctx, cmd, refusal, blocker)
	}
	retrier := node.runningChildRetrier()
	if retrier == nil {
		return false, nil
	}
	saved := make(chan struct{})
	defer close(saved)
	var saveErr error
	confirm := func(ctx context.Context) error {
		select {
		case <-saved:
		case <-ctx.Done():
			return ctx.Err()
		}
		var refusal string
		var err error
		if cmd.Reruns() {
			if saveErr != nil {
				return saveErr
			}
			refusal, _, err = r.childRefusal(ctx, cmd)
		}
		if err != nil || refusal != "" || r.stopRequested(ctx, plan) {
			return errors.Join(errChildRetryUnsafe, err)
		}
		return nil
	}
	retry := ChildStepRetry{Command: cmd, Confirm: confirm}
	if !cmd.Reruns() {
		retry.Change = func(ctx context.Context) (bool, string, error) { return r.changeChild(ctx, cmd) }
	}
	refusal, saveErr = retrier.RetryChildStep(ctx, retry)
	if saveErr != nil || refusal == dagrun.RefusedEnded {
		return false, saveErr
	}
	saveErr = r.saveAnswer(ctx, cmd, refusal, "")
	return true, saveErr
}

// IsConditional reports whether a step has preconditions, or a router that can
// pass it over.
func (p *Plan) IsConditional(stepName string) bool {
	node := p.GetNodeByName(stepName)
	return len(node.Step().Preconditions) > 0 || len(p.routes(node)) > 0
}

// checkCall returns nil when the routes and preconditions of a call are met for
// cmd, and otherwise their error or one of checkOnce.
func (r *Runner) checkCall(ctx context.Context, plan *Plan, node *Node, cmd dagrun.Command) error {
	return r.checkOnce(ctx, cmd, func(ctx context.Context) error {
		return r.evalCall(logger.WithValues(ctx, tag.Step(node.Name())), plan, node)
	})
}

// checkOnce returns the error of eval, which runs once for cmd. Only the first look
// at cmd waits for that, so that a slow check does not hold up other commands, and
// until it is done the error is errCommandNotChecked. A stop interrupts it, and the
// error is then errConditionInterrupted.
func (r *Runner) checkOnce(ctx context.Context, cmd dagrun.Command, eval func(ctx context.Context) error) error {
	r.mu.Lock()
	checkCtx := r.commandCheckCtx
	check, seen := r.commandChecks[cmd.ID]
	if !seen && checkCtx != nil {
		check = &commandCheck{done: make(chan struct{})}
		r.commandChecks[cmd.ID] = check
	}
	r.mu.Unlock()
	if check == nil {
		return errCommandNotChecked
	}
	if !seen {
		go func() {
			defer close(check.done)
			check.err = eval(checkCtx)
			if checkCtx.Err() != nil {
				check.err = errConditionInterrupted
			}
		}()
		select {
		case <-check.done:
		case <-ctx.Done():
		}
	}
	select {
	case <-check.done:
		return check.err
	default:
		return errCommandNotChecked
	}
}

// evalCall evaluates the routes and preconditions of node as its next execution
// would. It works on a copy, since node shows its latest end.
func (r *Runner) evalCall(ctx context.Context, plan *Plan, node *Node) error {
	next := NewNode(declaredStep(ctx, node.Name(), node), node.State())
	next.id = node.id
	ctx, err := r.setupVariables(ctx, plan, next)
	if err != nil {
		return err
	}
	ctx = r.setupNodeExecutionEnv(ctx, next)
	err, readErr := evalPreconditions(ctx, next, plan.routes(node), r.scriptedPrecondition(ctx, next))
	return errors.Join(err, readErr, maskedReadError(ctx, next))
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
// run again or get another result while its run is running, with the step that is in
// the way if one is. The reason is empty when it can.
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

// answerCommand answers cmd and returns the step that it queues, if any, which it
// can do also when the answer was not saved. Only the graph loop calls it.
func (r *Runner) answerCommand(ctx context.Context, plan *Plan, cmd dagrun.Command, queued map[*Node]*queuedStepRetry, progressCh chan ProgressUpdate, enqueue func(*Node)) (*Node, error) {
	if r.isAnswered(cmd) {
		return nil, r.saveStatus(ctx)
	}
	node, inChild := plan.GetNodeByName(cmd.Target.OwnStep()), cmd.Target.InChild()
	var refusal, blocker string
	if inChild {
		// Only this loop can start a call that has ended, so what the child runs
		// show now holds until it does.
		var err error
		if refusal, blocker, err = r.childRefusal(ctx, cmd); err != nil {
			return nil, err
		}
	}
	switch {
	case r.isCanceled() || plan.isCancelRequested() || ctx.Err() != nil:
		refusal, blocker = dagrun.RefusedStopping, ""
	case !inChild && cmd.SetsHold() && node != nil && !plan.IsAgent():
		return nil, r.answerHold(ctx, plan, node, cmd, enqueue)
	case !inChild && (cmd.Settles() || cmd.Delivers()) && node != nil && !plan.IsAgent():
		return nil, r.answerDecision(ctx, plan, node, cmd, progressCh, enqueue)
	case !cmd.Reruns() && (inChild && !cmd.ChangesWaiting() || !inChild && !cmd.SetsResult()):
		refusal = dagrun.RefusedUnsupported
	case refusal != "":
	case node == nil || !inChild && cmd.Target.Failure != ir.FailureID(r.attemptID, node.State().Epoch):
		refusal = dagrun.RefusedStale
	case queued[node] != nil && !inChild:
		refusal = dagrun.RefusedQueued
	case (inChild && node.Status() != ir.NodeNotStarted || node.Status() == ir.NodeFailed) &&
		!plan.runGraph(ctx).state[node.id].ended():
		return nil, errStepNotEnded
	default:
		refusal, blocker = plan.RerunRefusal(ctx, cmd.Target)
	}
	if refusal == "" && cmd.SetsResult() {
		return nil, r.answerResult(ctx, plan, node, cmd, progressCh, enqueue)
	}
	goesOn := cmd.Reruns()
	if refusal == "" && !goesOn {
		// The call has ended and does not wait to run, so nothing starts the child.
		var err error
		if goesOn, refusal, err = r.changeChild(ctx, cmd); err != nil {
			return nil, err
		}
	}
	if refusal != "" || !goesOn {
		return nil, r.saveAnswer(ctx, cmd, refusal, blocker)
	}

	// Only the scheduling state changes until the step gets its slot.
	queued[node] = &queuedStepRetry{step: declaredStep(ctx, node.Name(), node), Command: cmd}
	plan.runGraph(ctx).requeue(node.id)
	plan.mu.Lock()
	node.retryOf = node.Status()
	node.SetStatus(ir.NodeNotStarted)
	plan.mu.Unlock()
	err := r.saveAnswer(ctx, cmd, "", "")
	if err != nil && cmd.Reruns() {
		delete(queued, node)
		r.dropStepRetry(ctx, plan, node, enqueue)
		return nil, err
	}
	return node, err
}

// checkAgent returns a dagrun.RefusedError when cmd answers an agent session that cannot
// go on, or restarts one whose agent server the run does not reach. The session is that
// of a step of the run, or of a child run that waits, which the run continues. Any other
// error is one of checkOnce.
func (r *Runner) checkAgent(ctx context.Context, cmd dagrun.Command) error {
	session, answers := cmd.Target.Session, cmd.Answer != nil
	restarts := cmd.Settles() && cmd.Decision.Outcome == dagrun.OutcomeSessionRestarted
	// A run that was told to stop refuses cmd for that later.
	if session == nil || !answers && !restarts || r.isAnswered(cmd) || r.isCanceled() {
		return nil
	}
	onHost := session.OwnerWorkerID == r.workerID ||
		!dispatch.IsRemoteWorkerID(session.OwnerWorkerID) && !dispatch.IsRemoteWorkerID(r.workerID)
	switch {
	case answers && !onHost:
		return &dagrun.RefusedError{Reason: dagrun.RefusedAgentWorker}
	case !onHost || !answers && session.Provider != opencodehost.AgentProvider:
		return nil // A clean session does not need the host of the last one.
	}
	return r.checkOnce(ctx, cmd, func(ctx context.Context) error {
		waits, err := agentSessionWaits(ctx, cmd.Target)
		switch {
		case err != nil:
			logger.Warn(ctx, "Failed to reach the agent session", tag.Step(cmd.Target.Step), tag.Error(err))
			return &dagrun.RefusedError{Reason: dagrun.RefusedAgentHost}
		case answers && !waits:
			return &dagrun.RefusedError{Reason: dagrun.RefusedAgentSession}
		}
		return nil
	})
}

func agentSessionWaits(ctx context.Context, target dagrun.Target) (bool, error) {
	run := SessionRun(ctx, runctx.GetContext(ctx))
	dataDir := config.GetConfig(ctx).Paths.DataDir
	openCode := func() (opencodehost.Config, error) {
		host, connected, err := opencodehost.ConfigFromContext(ctx)
		if err == nil && !connected {
			err = errNoAgentServer
		}
		return host, err
	}
	if target.InChild() {
		childID := target.Path[len(target.Path)-1].RunID
		if target.SessionDAGName == "" {
			return agentsession.WaitsChild(ctx, target.Session, run, childID, target.Step, dataDir, openCode)
		}
		run.DAGName, run.DAGRunID = target.SessionDAGName, childID
	}
	return agentsession.Waits(ctx, target.Session, run, target.Step, dataDir, openCode)
}

// answerHold puts node on hold or releases it as cmd asks, answers cmd, and
// queues a released step that can start.
func (r *Runner) answerHold(ctx context.Context, plan *Plan, node *Node, cmd dagrun.Command, enqueue func(*Node)) error {
	current := node.State().Hold
	hold, refusal := cmd.Hold(current, node.Status() != ir.NodeNotStarted || node.retryOf != ir.NodeNotStarted)
	if refusal != "" {
		return r.saveAnswer(ctx, cmd, refusal, "")
	}
	plan.hold(ctx, node, hold)
	if err := r.saveAnswer(ctx, cmd, "", ""); err != nil {
		plan.hold(ctx, node, current)
		return err
	}
	if plan.runGraph(ctx).state[node.id].ready {
		enqueue(node)
	}
	return nil
}

// dropStepRetry ends a queued retry that did not start. It gives node back its
// earlier end, which decides the steps after it like any other. A stop aborts a call
// that waited, since its child run was told to go on: the next attempt of the run
// then starts the call again.
func (r *Runner) dropStepRetry(ctx context.Context, plan *Plan, node *Node, enqueue func(*Node)) {
	stopped := r.isCanceled() || ctx.Err() != nil
	plan.mu.Lock()
	if stopped && node.retryOf == ir.NodeWaiting {
		node.retryOf = ir.NodeAborted
	}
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
	// The steps after node wait again only once node actually gets its slot.
	inChild := retry.Target.InChild()
	plan.reopenAfter(ctx, node, retry.IncludeDownstream && retry.BypassPreconditions && !inChild)
	r.countEnd(node.retryOf, -1)
	r.forgetNodeError(node)
	// The reset depends on how the step ended.
	node.SetStatus(node.retryOf)
	node.retryOf = ir.NodeNotStarted
	previous := node.State()
	// The step reads its fields again, against the current environment.
	node.SetStep(retry.step)
	resetStepRetryNode(node, retry.step, false)
	node.forgetExecution()
	node.start(inChild)
	node.setEpoch(max(previous.Epoch, 1) + 1)
	if !inChild {
		// The call that retries a child run takes this time as a sign that its
		// retry_policy started the attempt.
		node.SetRetriedAt(previous.RetriedAt)
	}
	// Those of a call were checked before the retry was accepted.
	node.SetBypassPreconditions(retry.BypassPreconditions || inChild)
	if filepath.Dir(previous.Stdout) == r.logDir {
		node.mu.Lock()
		node.retryLog = strings.TrimSuffix(previous.Stdout, filepath.Ext(previous.Stdout))
		node.mu.Unlock()
	}
	return true
}

// reopenAfter lets the steps after node wait for it again, or stay blocked by another
// step. They lose what an earlier attempt left on them, such as a waiver of their
// preconditions, unless bypassPreconditions gives them one. The caller holds p.mu.
func (p *Plan) reopenAfter(ctx context.Context, node *Node, bypassPreconditions bool) {
	graph := p.runGraph(ctx)
	graph.start(node.id)
	for _, id := range graph.downstream(node.id) {
		next, state := p.nodeByID[id], graph.state[id]
		if state.kept {
			continue
		}
		if next.Status() != ir.NodeNotStarted {
			resetStepRetryNode(next, next.Step(), false)
		}
		next.SetBypassPreconditions(bypassPreconditions)
		next.showBlocked(state)
	}
}
