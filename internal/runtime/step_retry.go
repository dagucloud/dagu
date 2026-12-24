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
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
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

// CanRetryInChild reports whether root has a parallel step that can retry the
// failed steps of its child run childRunID, either while that parallel step
// runs or after it finished failed/partially_succeeded with no downstream step
// having consumed its result while the root still has active work.
func CanRetryInChild(root *ir.DAGRunStatus, childRunID string) bool {
	if root.Status != ir.Running || root.RetryDisabled || root.Ephemeral || dispatch.IsRemoteWorkerID(root.WorkerID) {
		return false
	}
	return slices.ContainsFunc(root.Nodes, func(node *ir.Node) bool {
		if !retriesChildSteps(node.Step) ||
			!slices.ContainsFunc(node.SubRuns, func(run ir.SubDAGRun) bool { return run.DAGRunID == childRunID }) {
			return false
		}
		if node.Status == ir.NodeRunning {
			return true
		}
		if node.Status != ir.NodeFailed && node.Status != ir.NodePartiallySucceeded {
			return false
		}
		return node.ChildRetryAvailable && rootHasActiveStep(root) && statusDependentsRetryable(root, node.Step.Name)
	})
}

func rootHasActiveStep(root *ir.DAGRunStatus) bool {
	return slices.ContainsFunc(root.Nodes, func(n *ir.Node) bool {
		return n.Status == ir.NodeRunning || n.Status == ir.NodeRetrying || n.Status == ir.NodeNotStarted
	})
}

// statusDependentsRetryable mirrors retryDependents on a persisted/socket
// DAGRunStatus snapshot, traversing explicit and inferred dependencies.
func statusDependentsRetryable(root *ir.DAGRunStatus, targetName string) bool {
	dependents := make(map[string][]*ir.Node, len(root.Nodes))
	for _, node := range root.Nodes {
		for _, dep := range node.Step.Depends {
			dependents[dep] = append(dependents[dep], node)
		}
		for _, dep := range node.Step.InferredDepends {
			dependents[dep.Step] = append(dependents[dep.Step], node)
		}
	}
	seen := map[string]bool{targetName: true}
	work := []string{targetName}
	for len(work) > 0 {
		curr := work[0]
		work = work[1:]
		for _, child := range dependents[curr] {
			if seen[child.Step.Name] {
				continue
			}
			seen[child.Step.Name] = true
			if child.StartedAt != "" || child.DoneCount != 0 {
				return false
			}
			blocked := child.Status == ir.NodeAborted &&
				(child.Error == ErrUpstreamFailed.Error() || child.Error == ErrUpstreamAborted.Error())
			if !blocked && child.Status != ir.NodeNotStarted {
				return false
			}
			work = append(work, child.Step.Name)
		}
	}
	return true
}

// retriesChildSteps reports whether step is a parallel call that can retry a
// step of a finished child while it runs or after it finishes before its
// result is consumed.
func retriesChildSteps(step ir.Step) bool {
	return step.Parallel != nil && step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == ""
}

var (
	errChildRetryUnavailable = errors.New("child step retry unavailable")
	errStepRetryUnavailable  = errors.New("step retry unavailable")
	// ErrParallelStepFinished reports that a running parallel executor closed
	// before taking a child step retry request.
	ErrParallelStepFinished = errors.New("parallel step finished")
)

// StepRetryRejectedError carries a caller-facing explanation for why a live
// step retry request was refused.
type StepRetryRejectedError struct {
	Reason string
}

func (e *StepRetryRejectedError) Error() string { return e.Reason }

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

// initialChildRetrySetter is implemented by executors that reopen a finished
// parallel step for one targeted child step retry.
type initialChildRetrySetter interface {
	SetInitialChildRetry(retry ChildStepRetry)
}

type liveChildRetryExec struct {
	retry              ChildStepRetry
	runParams          []executor.RunParams
	subRuns            []SubDAGRun
	previousStep       ir.Step
	previousState      NodeState
	previousNodeErrors []nodeFailure
}

// withLiveChildRetryContext scopes a targeted RetryPath and its child retry
// options to a single reopened parent step execution.
func withLiveChildRetryContext(ctx context.Context, stepName string, retry ChildStepRetry) context.Context {
	rc := runctx.GetContext(ctx)
	rc.RetryPath = dagrun.RetryPath{
		Hops:      []dagrun.RetryHop{{Step: stepName, RunID: retry.SubRunID}},
		Step:      retry.StepName,
		LocalOnly: true,
	}
	rc.IncludeDownstream = retry.IncludeDownstream
	rc.BypassPreconditions = retry.BypassPreconditions
	rc.TriggerActor = retry.Actor
	return runctx.WithContext(ctx, rc)
}

// RetryChildStep asks the parallel step req.ParentStep to retry a step of its
// child, either directly while the step runs or by reopening the finished step
// through the root graph loop. isLatest reports whether the failure is still
// the latest result of the child.
func (r *Runner) RetryChildStep(ctx context.Context, plan *Plan, req StepRetryRequest, isLatest func(context.Context) bool) error {
	node := plan.GetNodeByName(req.ParentStep)
	if node == nil || !retriesChildSteps(node.Step()) {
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
	retry := ChildStepRetry{StepRetryRequest: req, Confirm: confirm}
	if retrier := node.runningChildRetrier(); retrier != nil {
		err := retrier.RetryChildStep(ctx, retry)
		if !errors.Is(err, ErrParallelStepFinished) {
			return err
		}
	}
	return r.retryFinishedChildStep(ctx, plan, retry)
}

func (r *Runner) retryFinishedChildStep(ctx context.Context, _ *Plan, retry ChildStepRetry) error {
	r.mu.RLock()
	requests, done := r.retryRequests, r.stepsDone
	r.mu.RUnlock()
	if requests == nil {
		return errChildRetryUnavailable
	}
	req := retryAdmission{
		ctx:   ctx,
		step:  retry.ParentStep,
		child: &retry,
		reply: make(chan error, 1),
	}
	select {
	case requests <- req:
	case <-done:
		return errChildRetryUnavailable
	case <-ctx.Done():
		return ctx.Err()
	}
	// The unbuffered handoff commits the graph loop to replying. Cancellation
	// after its decision must not turn an acceptance into a rejection.
	return <-req.reply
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
	child         *ChildStepRetry
	reply         chan error
}

type queuedStepRetry struct {
	step             ir.Step
	dependents       []*Node
	previousStatus   ir.NodeStatus
	countedInMetrics bool
	child            *ChildStepRetry
	runParams        []executor.RunParams
	subRuns          []SubDAGRun
}

// NodesWithFailures snapshots node data and failure IDs together. A retry cannot
// replace a failure between copying its error and copying its offer.
func (r *Runner) NodesWithFailures(plan *Plan) ([]NodeData, map[string]string) {
	nodes, failures, _ := r.NodesWithRetryOffers(plan)
	return nodes, failures
}

// NodesWithRetryOffers snapshots node data together with retryable root step
// failure IDs and finished parallel steps eligible for live child retry in
// this root attempt.
func (r *Runner) NodesWithRetryOffers(plan *Plan) ([]NodeData, map[string]string, map[string]bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	nodes := plan.NodeData()
	if r.canceled != 0 || r.failed != 0 {
		return nodes, nil, nil
	}
	failures := maps.Clone(r.retryableFailures)
	if r.retryRequests == nil || plan.isCancelRequested() || len(r.finishedInAttempt) == 0 ||
		(len(r.activeNodes) == 0 && len(r.queuedRetries) == 0) {
		return nodes, failures, nil
	}
	var childRetries map[string]bool
	for node := range r.finishedInAttempt {
		if !retriesChildSteps(node.Step()) {
			continue
		}
		if _, isActive := r.activeNodes[node]; isActive {
			continue
		}
		if _, isQueued := r.queuedRetries[node]; isQueued {
			continue
		}
		status := node.Status()
		if status != ir.NodeFailed && status != ir.NodePartiallySucceeded {
			continue
		}
		if _, blocker, _ := retryDependents(plan, node, r.queuedRetries); blocker != nil {
			continue
		}
		if childRetries == nil {
			childRetries = make(map[string]bool)
		}
		childRetries[node.Name()] = true
	}
	return nodes, failures, childRetries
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
	req := retryAdmission{ctx: ctx, step: step, failure: failure, reply: make(chan error, 1)}
	select {
	case requests <- req:
	case <-done:
		return false
	case <-ctx.Done():
		return false
	}
	// The unbuffered handoff commits the graph loop to replying. Cancellation
	// after its decision must not turn an acceptance into a rejection.
	return <-req.reply == nil
}

// offerStepRetry gives the failure of node an ID when it can be retried.
func (r *Runner) offerStepRetry(ctx context.Context, plan *Plan, node *Node, queued map[*Node]*queuedStepRetry) {
	if !isFailedCommand(node) || node.ShouldContinue(ctx) {
		return
	}
	if _, blocker, _ := retryDependents(plan, node, queued); blocker != nil {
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
// When one of them already ran, is already queued, or was settled for a reason
// other than an upstream failure or abort in this graph, it returns that
// blocking node and reports whether it was already queued.
func retryDependents(plan *Plan, target *Node, queued map[*Node]*queuedStepRetry) (dependents []*Node, blocker *Node, isQueued bool) {
	seen := map[int]bool{target.id: true}
	work := []*Node{target}
	for i := 0; i < len(work); i++ {
		for _, id := range plan.Dependents(work[i].id) {
			if seen[id] {
				continue
			}
			seen[id] = true
			child := plan.GetNode(id)
			if _, ok := queued[child]; ok {
				return nil, child, true
			}
			s := child.State()
			if !s.StartedAt.IsZero() || s.DoneCount != 0 {
				return nil, child, false
			}
			blocked := s.Status == ir.NodeAborted && (s.Error == ErrUpstreamFailed || s.Error == ErrUpstreamAborted)
			if !blocked && s.Status != ir.NodeNotStarted {
				return nil, child, false
			}
			work = append(work, child)
		}
	}
	return work[1:], nil, false
}

// dispatchStepRetry starts the queued retry of node. When the run ends first,
// the target child is no longer current, or the stop cannot be read, it
// returns false and node keeps its earlier state.
func (r *Runner) dispatchStepRetry(ctx context.Context, plan *Plan, node *Node, retry *queuedStepRetry) (bool, error) {
	stopped, err := r.stopRequested(ctx, plan)
	if err != nil || stopped {
		plan.restoreStepRetry(node)
		return false, err
	}
	if retry.child != nil {
		if err := retry.child.Confirm(ctx); err != nil {
			plan.restoreStepRetry(node)
			return false, err
		}
	}
	if !r.startStepRetry(ctx, plan, node, retry) {
		plan.restoreStepRetry(node)
		if !r.isCanceled() {
			settleBlockedNodes(ctx, plan, retry.dependents)
		}
		return false, nil
	}
	settleBlockedNodes(ctx, plan, retry.dependents)
	return true, nil
}

// restoreStepRetry gives node back the status that it had before its retry
// was queued.
func (p *Plan) restoreStepRetry(node *Node) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if node.retryPendingStatus != ir.NodeNotStarted {
		node.SetStatus(node.retryPendingStatus)
		node.retryPendingStatus = ir.NodeNotStarted
	}
}

// acceptStepRetry queues the retry that req names and returns its node, or an
// error when the retry cannot be admitted. Only the graph loop calls it.
func (r *Runner) acceptStepRetry(
	ctx context.Context,
	plan *Plan,
	req retryAdmission,
	queued map[*Node]*queuedStepRetry,
	active map[*Node]struct{},
	finishedInAttempt map[*Node]struct{},
) (*Node, error) {
	if req.child != nil {
		return r.acceptFinishedChildStepRetry(ctx, plan, req, queued, active, finishedInAttempt)
	}
	node := plan.GetNodeByName(req.step)
	if node == nil || node.Status() != ir.NodeFailed {
		return nil, errStepRetryUnavailable
	}
	dependents, blocker, _ := retryDependents(plan, node, queued)
	if blocker != nil {
		return nil, errStepRetryUnavailable
	}
	// Serialize admission with stop. Only the graph loop mutates the queue.
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	stopping := r.canceled != 0 || r.failed != 0 || plan.cancelRequested || ctx.Err() != nil
	if stopping || req.ctx.Err() != nil || r.retryableFailures[req.step] != req.failure {
		return nil, errStepRetryUnavailable
	}
	running := slices.ContainsFunc(plan.nodes, func(n *Node) bool { return n.Status() == ir.NodeRunning })
	if !running && len(queued) == 0 {
		return nil, errStepRetryUnavailable
	}
	delete(r.retryableFailures, req.step)
	// Only the scheduling state changes until dispatch commits.
	queued[node] = &queuedStepRetry{
		step:             declaredStep(ctx, req.step, node),
		dependents:       dependents,
		previousStatus:   ir.NodeFailed,
		countedInMetrics: true,
	}
	node.retryPendingStatus = ir.NodeFailed
	node.SetStatus(ir.NodeNotStarted)
	return node, nil
}

func (r *Runner) acceptFinishedChildStepRetry(
	ctx context.Context,
	plan *Plan,
	req retryAdmission,
	queued map[*Node]*queuedStepRetry,
	active map[*Node]struct{},
	finishedInAttempt map[*Node]struct{},
) (*Node, error) {
	node := plan.GetNodeByName(req.step)
	if node == nil || !retriesChildSteps(node.Step()) {
		return nil, errChildRetryUnavailable
	}
	if _, isActive := active[node]; isActive {
		return nil, errChildRetryUnavailable
	}
	if _, isQueued := queued[node]; isQueued {
		return nil, errChildRetryUnavailable
	}
	if _, finished := finishedInAttempt[node]; !finished {
		return nil, errChildRetryUnavailable
	}
	status := node.Status()
	if status != ir.NodeFailed && status != ir.NodePartiallySucceeded {
		return nil, errChildRetryUnavailable
	}
	subRuns := slices.Clone(node.State().SubRuns)
	if !slices.ContainsFunc(subRuns, func(sr SubDAGRun) bool { return sr.DAGRunID == req.child.SubRunID }) {
		return nil, errChildRetryUnavailable
	}
	dependents, blocker, isQueued := retryDependents(plan, node, queued)
	if blocker != nil {
		if isQueued {
			return nil, &StepRetryRejectedError{
				Reason: fmt.Sprintf("step %q is already queued after %q; retry after the root DAG-run finishes", blocker.Name(), node.Name()),
			}
		}
		return nil, &StepRetryRejectedError{
			Reason: fmt.Sprintf("step %q already used the result of %q; retry after the root DAG-run finishes", blocker.Name(), node.Name()),
		}
	}
	if req.ctx.Err() != nil {
		return nil, errChildRetryUnavailable
	}
	// Re-verify the child failure under serialized graph-loop admission before
	// locking so a stale request that passed pre-check before another retry
	// replaced the child attempt is rejected instead of accepted.
	if req.child.Confirm != nil {
		if err := req.child.Confirm(req.ctx); err != nil {
			return nil, err
		}
	}
	// Serialize admission with stop. Only the graph loop mutates the queue.
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	stopping := r.canceled != 0 || r.failed != 0 || plan.cancelRequested || ctx.Err() != nil
	if stopping || req.ctx.Err() != nil {
		return nil, errChildRetryUnavailable
	}
	running := slices.ContainsFunc(plan.nodes, func(n *Node) bool { return n.Status() == ir.NodeRunning })
	if !running && len(queued) == 0 {
		return nil, errChildRetryUnavailable
	}
	queued[node] = &queuedStepRetry{
		step:             declaredStep(ctx, req.step, node),
		dependents:       dependents,
		previousStatus:   status,
		countedInMetrics: true,
		child:            req.child,
		runParams:        node.savedParallelRunParams(),
		subRuns:          subRuns,
	}
	node.retryPendingStatus = status
	node.SetStatus(ir.NodeNotStarted)
	return node, nil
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
	// the step actually gets its slot. A join may still be NotStarted.
	for _, child := range retry.dependents {
		child.SetBypassPreconditions(false)
		child.setReopenedIncomplete(false)
		if child.Status() == ir.NodeAborted && (child.Error() == ErrUpstreamFailed || child.Error() == ErrUpstreamAborted) {
			child.clearStateForRetry(child.Step())
		}
	}
	if retry.countedInMetrics {
		switch retry.previousStatus {
		case ir.NodeFailed:
			r.metrics.failedNodes--
		case ir.NodePartiallySucceeded:
			r.metrics.completedNodes--
		case ir.NodeNotStarted, ir.NodeRunning, ir.NodeAborted, ir.NodeSucceeded, ir.NodeSkipped, ir.NodeWaiting, ir.NodeRejected, ir.NodeRetrying:
		}
	}
	previousNodeErrors := r.takeNodeErrors(node)
	node.retryPendingStatus = ir.NodeNotStarted
	previousStep := node.Step()
	previous := node.State()
	previousSnapshot := previous
	previousSnapshot.Status = retry.previousStatus
	previousSnapshot.SubRuns = slices.Clone(previous.SubRuns)
	previousSnapshot.SubRunsRepeated = slices.Clone(previous.SubRunsRepeated)
	previousSnapshot.StatusDetails = slices.Clone(previous.StatusDetails)
	previousSnapshot.PreconditionResults = slices.Clone(previous.PreconditionResults)
	previousSnapshot.NotRoutedBy = slices.Clone(previous.NotRoutedBy)
	previousSnapshot.MaskedOutputs = previous.MaskedOutputs.Clone()
	// A step retry stays in the same review iteration, but must evaluate
	// the command again against the current environment.
	node.clearStateForRetry(retry.step)
	if retry.child != nil {
		// Keep the original child runs visible while the reopened parallel step
		// prepares its executor.
		node.SetSubRuns(previous.SubRuns)
	}
	node.cmdEvaluated.Store(false)
	node.setRepeatCheck(nil)
	node.SetStatus(ir.NodeRunning)
	// A manual execution does not replenish the automatic retry budget.
	node.SetRetryCount(previous.RetryCount)
	node.SetRetriedAt(previous.RetriedAt)
	node.mu.Lock()
	node.reopenedIncomplete = false
	node.retryLog = strings.TrimSuffix(previous.Stdout, filepath.Ext(previous.Stdout))
	if retry.child != nil {
		// The parent step already ran; bypassPreconditions on the request
		// applies inside the retried child run, not to the parent wrapper.
		node.bypassPreconditions = true
		node.liveChildRetry = &liveChildRetryExec{
			retry:              *retry.child,
			runParams:          retry.runParams,
			subRuns:            retry.subRuns,
			previousStep:       previousStep,
			previousState:      previousSnapshot,
			previousNodeErrors: previousNodeErrors,
		}
	} else {
		node.bypassPreconditions = false
		node.liveChildRetry = nil
	}
	node.continueOnStart = -1
	node.cmd = nil
	node.cmdReturned = false
	node.done.Store(false)
	node.mu.Unlock()
	return true
}
