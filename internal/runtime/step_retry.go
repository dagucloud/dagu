// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

// StepRetryRequest names one failure to retry in a running local root attempt:
// a failed command of the root run or, with SubRunID, a failed step of a
// finished child run that the parallel step ParentStep called.
type StepRetryRequest struct {
	Run       ir.DAGRunRef `json:"run"`
	AttemptID string       `json:"attemptId"`
	StepName  string       `json:"stepName"`
	// FailureID is the FailureID of the failed root command, or the attempt ID
	// of the child run.
	FailureID string `json:"failureId"`

	ParentStep          string `json:"parentStep,omitempty"`
	SubRunID            string `json:"subRunId,omitempty"`
	IncludeDownstream   bool   `json:"includeDownstream,omitempty"`
	BypassPreconditions bool   `json:"bypassPreconditions,omitempty"`
	Actor               string `json:"actor,omitempty"`
}

// MatchesChild reports whether child still ended with the failure that the
// request names.
func (req StepRetryRequest) MatchesChild(child *ir.DAGRunStatus) bool {
	if child.Parent != req.Run || child.DAGRunID != req.SubRunID || child.AttemptID != req.FailureID {
		return false
	}
	node, err := child.NodeByName(req.StepName)
	return err == nil && RetryableChildStep(child, node)
}

// RetryableChildStep reports whether node failed in a finished local child of
// a root run in a way that the parallel step that called the child can retry.
// It does not tell whether that parallel step still runs.
func RetryableChildStep(child *ir.DAGRunStatus, node *ir.Node) bool {
	finished := child.FinishedAt != "" && (child.Status == ir.Failed || child.Status == ir.PartiallySucceeded)
	directChild := !child.Parent.Zero() && child.Parent == child.Root
	if !finished || !directChild || child.AttemptID == "" || child.RetryDisabled || child.Ephemeral ||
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

// CanRetryInChild reports whether root runs a parallel step that can retry the
// failed steps of its child run childRunID.
func CanRetryInChild(root *ir.DAGRunStatus, childRunID string) bool {
	if root.Status != ir.Running || root.RetryDisabled || root.Ephemeral || dispatch.IsRemoteWorkerID(root.WorkerID) {
		return false
	}
	return slices.ContainsFunc(root.Nodes, func(node *ir.Node) bool {
		return node.Status == ir.NodeRunning && retriesChildSteps(node.Step) &&
			slices.ContainsFunc(node.SubRuns, func(run ir.SubDAGRun) bool { return run.DAGRunID == childRunID })
	})
}

// retriesChildSteps reports whether step is a parallel call that can retry a
// step of a finished child while it runs.
func retriesChildSteps(step ir.Step) bool {
	return step.Parallel != nil && step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == ""
}

var errChildRetryUnavailable = errors.New("child step retry unavailable")

// ChildStepRetry is a retry of a step of a finished child run.
type ChildStepRetry struct {
	StepRetryRequest
	// Confirm returns an error once the failure is no longer the latest result
	// of the child, or once the run stops. It reads the store.
	Confirm func(ctx context.Context) error
}

// ChildStepRetrier is an executor that can retry a step of a child run that
// ended while the executor still runs.
type ChildStepRetrier interface {
	// RetryChildStep queues the retry. A nil error means that it was accepted,
	// not that it ran.
	RetryChildStep(ctx context.Context, retry ChildStepRetry) error
}

// RetryChildStep asks the running step req.ParentStep to retry a step of its
// child. isLatest reports whether the failure is still the latest result of
// the child.
func (r *Runner) RetryChildStep(ctx context.Context, plan *Plan, req StepRetryRequest, isLatest func(context.Context) bool) error {
	node := plan.GetNodeByName(req.ParentStep)
	if node == nil || !retriesChildSteps(node.Step()) {
		return errChildRetryUnavailable
	}
	retrier := node.runningChildRetrier()
	if retrier == nil {
		return errChildRetryUnavailable
	}
	confirm := func(ctx context.Context) error {
		if !isLatest(ctx) {
			return errChildRetryUnavailable
		}
		stopped, err := r.stopRequested(ctx, plan)
		if err != nil {
			return err
		}
		if stopped {
			return errChildRetryUnavailable
		}
		return nil
	}
	if err := confirm(ctx); err != nil {
		return err
	}
	return retrier.RetryChildStep(ctx, ChildStepRetry{StepRetryRequest: req, Confirm: confirm})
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
// recorded the stop so far.
func (r *Runner) stopRequested(ctx context.Context, plan *Plan) (bool, error) {
	if r.isCanceled() || plan.isCancelRequested() {
		return true, nil
	}
	if r.checkAttemptStop == nil {
		return false, nil
	}
	stopped, err := r.checkAttemptStop(ctx)
	if err != nil {
		return false, fmt.Errorf("check stop before step retry: %w", err)
	}
	return stopped, nil
}

type retryAdmission struct {
	ctx           context.Context
	step, failure string
	accepted      chan bool
}

type queuedStepRetry struct {
	step       ir.Step
	dependents []*Node
}

// NodesWithFailures snapshots node data and failure IDs together. A retry cannot
// replace a failure between copying its error and copying its offer.
func (r *Runner) NodesWithFailures(plan *Plan) ([]NodeData, map[string]string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	nodes := plan.NodeData()
	if r.canceled != 0 || r.failed != 0 {
		return nodes, nil
	}
	return nodes, maps.Clone(r.retryableFailures)
}

// withdrawStepRetries withdraws the offers of the steps before child, which was
// skipped or rejected and so cannot run after a retry of them.
func (r *Runner) withdrawStepRetries(plan *Plan, child *Node) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.retryableFailures) == 0 {
		return
	}
	seen := make(map[int]bool)
	work := plan.Dependencies(child.id)
	for len(work) > 0 && len(r.retryableFailures) > 0 {
		id := work[0]
		work = work[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		delete(r.retryableFailures, plan.GetNode(id).Name())
		work = append(work, plan.Dependencies(id)...)
	}
}

// RetryFailedStep asks the running graph to schedule one failed command.
// Acceptance does not imply that the command has started or succeeded.
func (r *Runner) RetryFailedStep(ctx context.Context, plan *Plan, step, failure string) bool {
	r.mu.RLock()
	requests, done := r.retryRequests, r.stepsDone
	valid := failure != "" && r.retryableFailures[step] == failure
	r.mu.RUnlock()
	if !valid || requests == nil {
		return false
	}
	if stopped, err := r.stopRequested(ctx, plan); err != nil || stopped {
		if err != nil {
			logger.Warn(ctx, "Step retry refused", tag.Step(step), tag.Error(err))
		}
		return false
	}
	req := retryAdmission{ctx, step, failure, make(chan bool, 1)}
	select {
	case requests <- req:
	case <-done:
		return false
	case <-ctx.Done():
		return false
	}
	// The unbuffered handoff commits the graph loop to replying. Cancellation
	// after its decision must not turn an acceptance into a rejection.
	return <-req.accepted
}

// offerStepRetry gives the failure of node an ID when it can be retried.
func (r *Runner) offerStepRetry(ctx context.Context, plan *Plan, node *Node, queued map[*Node]*queuedStepRetry) {
	if !isFailedCommand(node) || node.ShouldContinue(ctx) {
		return
	}
	if _, safe := retryDependents(plan, node, queued); !safe {
		return
	}
	id := uuid.NewString()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retryableFailures == nil {
		r.retryableFailures = make(map[string]string)
	}
	r.retryableFailures[node.Name()] = id
}

// isFailedCommand reports whether node is a plain command that ran once and
// exited with an error, so that running it again repeats nothing else.
func isFailedCommand(node *Node) bool {
	step, state := node.Step(), node.State()
	plainCommand := step.ExecutorConfig.IsCommand() &&
		step.RepeatPolicy.RepeatMode == "" &&
		step.Nodes == nil &&
		step.Container == nil &&
		step.Approval == nil
	if !plainCommand || state.Build != nil || state.Unsettled || state.ExitCode <= 0 {
		return false
	}
	_, exited := errors.AsType[*exec.ExitError](state.Error)
	return exited
}

// retryDependents returns every step after target, along inferred edges too.
// It reports false when one of them already ran or was settled for a reason
// other than a failure in this graph, so that a retry would change its input.
func retryDependents(plan *Plan, target *Node, queued map[*Node]*queuedStepRetry) ([]*Node, bool) {
	seen := map[int]bool{target.id: true}
	work := []*Node{target}
	for i := 0; i < len(work); i++ {
		for _, id := range plan.Dependents(work[i].id) {
			if seen[id] {
				continue
			}
			seen[id] = true
			child := plan.GetNode(id)
			s := child.State()
			if _, ok := queued[child]; ok || !s.StartedAt.IsZero() || s.DoneCount != 0 {
				return nil, false
			}
			blocked := s.Status == ir.NodeAborted && (s.Error == ErrUpstreamFailed || s.Error == ErrUpstreamAborted)
			if !blocked && s.Status != ir.NodeNotStarted {
				return nil, false
			}
			work = append(work, child)
		}
	}
	return work[1:], true
}

// dispatchStepRetry starts the queued retry of node. When the run
// ends first or the stop cannot be read, it returns false and node keeps its earlier failure.
func (r *Runner) dispatchStepRetry(ctx context.Context, plan *Plan, node *Node, retry *queuedStepRetry) (bool, error) {
	stopped, err := r.stopRequested(ctx, plan)
	if err != nil || stopped || !r.startStepRetry(ctx, plan, node, retry) {
		plan.restoreStepRetry(node)
		return false, err
	}
	settleBlockedNodes(ctx, plan, retry.dependents)
	return true, nil
}

// restoreStepRetry gives node back the failure that it had before its retry
// was queued.
func (p *Plan) restoreStepRetry(node *Node) {
	p.mu.Lock()
	defer p.mu.Unlock()
	node.retryPending = false
	node.SetStatus(ir.NodeFailed)
}

// acceptStepRetry queues the retry that req names and returns its node, or nil
// when the failure cannot be retried anymore. Only the graph loop calls it.
func (r *Runner) acceptStepRetry(ctx context.Context, plan *Plan, req retryAdmission, queued map[*Node]*queuedStepRetry) *Node {
	node := plan.GetNodeByName(req.step)
	if node == nil || node.Status() != ir.NodeFailed {
		return nil
	}
	dependents, safe := retryDependents(plan, node, queued)
	if !safe {
		return nil
	}
	// Serialize admission with stop. Only the graph loop mutates the queue.
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	stopping := r.canceled != 0 || r.failed != 0 || plan.cancelRequested || ctx.Err() != nil
	if stopping || req.ctx.Err() != nil || r.retryableFailures[req.step] != req.failure {
		return nil
	}
	running := slices.ContainsFunc(plan.nodes, func(n *Node) bool { return n.Status() == ir.NodeRunning })
	if !running && len(queued) == 0 {
		return nil
	}
	delete(r.retryableFailures, req.step)
	// Only the scheduling state changes until dispatch commits.
	queued[node] = &queuedStepRetry{step: declaredStep(ctx, req.step, node), dependents: dependents}
	node.retryPending = true
	node.SetStatus(ir.NodeNotStarted)
	return node
}

// startStepRetry resets node and the steps that its failure blocked, and marks
// node as running. It returns false when the run stops or its time is up.
func (r *Runner) startStepRetry(ctx context.Context, plan *Plan, node *Node, retry *queuedStepRetry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if r.canceled != 0 || plan.cancelRequested || ctx.Err() != nil {
		return false
	}
	// Reopen blocked descendants and revoke the earlier waiver only when
	// the command actually gets its slot. A join may still be NotStarted.
	for _, child := range retry.dependents {
		child.SetBypassPreconditions(false)
		if child.Status() == ir.NodeAborted && (child.Error() == ErrUpstreamFailed || child.Error() == ErrUpstreamAborted) {
			child.clearStateForRetry(child.Step())
		}
	}
	r.metrics.failedNodes--
	r.forgetNodeError(node)
	node.retryPending = false
	previous := node.State()
	// A step retry stays in the same review iteration, but must evaluate
	// the command again against the current environment.
	node.clearStateForRetry(retry.step)
	node.cmdEvaluated.Store(false)
	node.setRepeatCheck(nil)
	node.SetStatus(ir.NodeRunning)
	// A manual execution does not replenish the automatic retry budget.
	node.SetRetryCount(previous.RetryCount)
	node.SetRetriedAt(previous.RetriedAt)
	node.mu.Lock()
	node.retryLog = strings.TrimSuffix(previous.Stdout, filepath.Ext(previous.Stdout))
	node.bypassPreconditions = false
	node.continueOnStart = -1
	node.cmd = nil
	node.cmdReturned = false
	node.done.Store(false)
	node.mu.Unlock()
	return true
}
