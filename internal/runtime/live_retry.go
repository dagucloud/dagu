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
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/google/uuid"
)

type liveRetryRequest struct {
	ctx           context.Context
	step, failure string
	accepted      chan bool
}

type queuedLiveRetry struct {
	step       *ir.Step
	dependents []*Node
}

// LiveNodes snapshots node data and failure IDs together. A retry cannot
// replace a failure between copying its error and copying its offer.
func (r *Runner) LiveNodes(plan *Plan) ([]NodeData, map[string]string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	nodes := plan.NodeData()
	if r.canceled != 0 || r.failed != 0 {
		return nodes, nil
	}
	return nodes, maps.Clone(r.liveRetries)
}

// A join can become skipped or rejected after an earlier parent failed.
// Only its ancestors can have lost eligibility.
func (r *Runner) withdrawLiveRetries(plan *Plan, child *Node) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.liveRetries) == 0 {
		return
	}
	seen := make(map[int]bool)
	work := plan.Dependencies(child.id)
	for len(work) > 0 && len(r.liveRetries) > 0 {
		id := work[0]
		work = work[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		delete(r.liveRetries, plan.GetNode(id).Name())
		work = append(work, plan.Dependencies(id)...)
	}
}

// RetryFailedStep asks the running graph to schedule one failed command.
// Acceptance does not imply that the command has started or succeeded.
func (r *Runner) RetryFailedStep(ctx context.Context, step, failure string) bool {
	r.mu.RLock()
	requests, done := r.retryRequests, r.stepsDone
	valid := failure != "" && r.liveRetries[step] == failure
	r.mu.RUnlock()
	if !valid || requests == nil {
		return false
	}
	req := liveRetryRequest{ctx, step, failure, make(chan bool, 1)}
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

func (r *Runner) offerLiveRetry(ctx context.Context, plan *Plan, node *Node, queued map[*Node]*queuedLiveRetry) {
	step, state := node.Step(), node.State()
	if !step.ExecutorConfig.IsCommand() || step.RepeatPolicy.RepeatMode != "" || step.Nodes != nil || step.Container != nil || step.Approval != nil || state.Build != nil || state.Unsettled || state.ExitCode <= 0 {
		return
	}
	if _, ok := errors.AsType[*exec.ExitError](state.Error); !ok || node.ShouldContinue(ctx) {
		return
	}
	if _, safe := liveRetryDependents(plan, node, queued); !safe {
		return
	}
	id := uuid.NewString()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.liveRetries == nil {
		r.liveRetries = make(map[string]string)
	}
	r.liveRetries[step.Name] = id
}

// Walk actual edges, including inferred ones. Restored errors do not have
// the sentinel identity of a block propagated by this graph.
func liveRetryDependents(plan *Plan, target *Node, queued map[*Node]*queuedLiveRetry) ([]*Node, bool) {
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

// The file lock orders each decision against Abort in another process.
// Take it before the runner lock so no filesystem I/O holds the latter.
func (r *Runner) guardLiveRetry(ctx context.Context, commit func()) error {
	if r.checkLiveStop == nil {
		commit()
		return nil
	}
	checked := false
	err := persis.WithAttemptCancelLock(ctx, r.attemptDir, func() error {
		checked = true
		stopped, err := r.checkLiveStop(ctx)
		if err != nil {
			return fmt.Errorf("check stop before live retry: %w", err)
		}
		if !stopped {
			commit()
		}
		return nil
	})
	if !checked {
		// Stop can publish even when neither side can open the lock.
		// Honor that stop, but never grant a retry on an unlocked read.
		if stopped, _ := r.checkLiveStop(ctx); stopped {
			return nil
		}
	}
	return err
}

func (r *Runner) reserveNode(node *Node) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.canceled != 0 || node.Status() != ir.NodeNotStarted {
		return false
	}
	node.SetStatus(ir.NodeRunning)
	return true
}

// Reserve Running before the final marker read: a stop writer can time out
// on the file lock and publish independently. Keep the previous command
// result until the read succeeds so a failed check can restore it.
func (r *Runner) dispatchNode(ctx context.Context, plan *Plan, node *Node, retry *queuedLiveRetry) (bool, error) {
	if retry == nil {
		return r.reserveNode(node), nil
	}

	var started bool
	var checkErr error
	err := r.guardLiveRetry(ctx, func() {
		if !r.reserveNode(node) {
			return
		}
		if r.checkLiveStop != nil {
			stopped, err := r.checkLiveStop(ctx)
			if err != nil {
				checkErr = fmt.Errorf("check stop at live dispatch: %w", err)
				return
			}
			if stopped {
				return
			}
		}
		started = r.startLiveRetry(plan, node, retry)
	})
	if started {
		settleBlockedNodes(ctx, plan, retry.dependents)
	} else {
		plan.restoreLiveRetry(node)
	}
	return started, errors.Join(err, checkErr)
}

func (p *Plan) restoreLiveRetry(node *Node) {
	p.mu.Lock()
	defer p.mu.Unlock()
	node.retryPending = false
	node.SetStatus(ir.NodeFailed)
}

func (r *Runner) acceptLiveRetry(ctx context.Context, plan *Plan, req liveRetryRequest, queued map[*Node]*queuedLiveRetry) *Node {
	node := plan.GetNodeByName(req.step)
	if node == nil || node.Status() != ir.NodeFailed {
		return nil
	}
	dependents, safe := liveRetryDependents(plan, node, queued)
	if !safe {
		return nil
	}
	steps := GetDAGContext(ctx).DAG.Steps
	for i := range steps {
		if steps[i].Name != req.step {
			continue
		}
		// Serialize admission with stop. Only the graph loop mutates the queue.
		r.mu.Lock()
		defer r.mu.Unlock()
		plan.mu.Lock()
		defer plan.mu.Unlock()
		if r.canceled != 0 || r.failed != 0 || plan.cancelRequested || ctx.Err() != nil || req.ctx.Err() != nil || r.liveRetries[req.step] != req.failure {
			return nil
		}
		active := len(queued) > 0
		for _, other := range plan.nodes {
			if other.Status() == ir.NodeRunning {
				active = true
				break
			}
		}
		if !active {
			return nil
		}
		delete(r.liveRetries, req.step)
		// Only the scheduling state changes until dispatch commits.
		queued[node] = &queuedLiveRetry{step: &steps[i], dependents: dependents}
		node.retryPending = true
		node.SetStatus(ir.NodeNotStarted)
		return node
	}
	return nil
}

func (r *Runner) startLiveRetry(plan *Plan, node *Node, retry *queuedLiveRetry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if r.canceled != 0 || plan.cancelRequested {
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
	// A live retry stays in the same review iteration, but must evaluate
	// the command again against the current environment.
	node.clearStateForRetry(*retry.step)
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
	node.continueOnDecision = nil
	node.cmd = nil
	node.cmdReturned = false
	node.done.Store(false)
	node.mu.Unlock()
	return true
}
