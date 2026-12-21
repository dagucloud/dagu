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

func (r *Runner) offerLiveRetry(ctx context.Context, plan *Plan, node *Node, queued map[*Node]bool) {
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
func liveRetryDependents(plan *Plan, target *Node, queued map[*Node]bool) ([]*Node, bool) {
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

// NodeRunning reserves dispatch. Recheck after reservation because a stop
// writer unable to acquire the lock can still publish a durable marker.
// A stop after the final read signals an already dispatched step.
func (r *Runner) dispatchNode(ctx context.Context, node *Node, live bool) (bool, error) {
	started := false
	start := func() {
		r.mu.RLock()
		defer r.mu.RUnlock()
		if r.canceled == 0 && node.Status() == ir.NodeNotStarted {
			node.SetStatus(ir.NodeRunning)
			started = true
		}
	}
	if live {
		var checkErr error
		err := r.guardLiveRetry(ctx, func() {
			start()
			if !started || r.checkLiveStop == nil {
				return
			}
			stopped, err := r.checkLiveStop(ctx)
			if err != nil {
				checkErr = fmt.Errorf("check stop at live dispatch: %w", err)
			} else if stopped {
				started = false
				node.SetStatus(ir.NodeAborted)
				r.finishNode(node, nil)
			}
		})
		if checkErr != nil {
			return false, checkErr
		}
		return started, err
	}
	start()
	return started, nil
}

func (r *Runner) acceptLiveRetry(ctx context.Context, plan *Plan, req liveRetryRequest, queued map[*Node]bool) (*Node, []*Node) {
	node := plan.GetNodeByName(req.step)
	if node == nil || node.Status() != ir.NodeFailed {
		return nil, nil
	}
	dependents, safe := liveRetryDependents(plan, node, queued)
	if !safe {
		return nil, nil
	}
	for _, step := range GetDAGContext(ctx).DAG.Steps {
		if step.Name != req.step {
			continue
		}
		// Serialize the decision with stop and make the reset indivisible to
		// NodeData snapshots. Only the graph loop mutates the ready queue.
		r.mu.Lock()
		defer r.mu.Unlock()
		plan.mu.Lock()
		defer plan.mu.Unlock()
		if r.canceled != 0 || r.failed != 0 || plan.cancelRequested || ctx.Err() != nil || req.ctx.Err() != nil || r.liveRetries[req.step] != req.failure {
			return nil, nil
		}
		active := len(queued) > 0
		for _, other := range plan.nodes {
			if other.Status() == ir.NodeRunning {
				active = true
				break
			}
		}
		if !active {
			return nil, nil
		}
		delete(r.liveRetries, req.step)
		r.metrics.failedNodes--
		delete(r.nodeErrors, node)
		previous := node.State()
		stdout := previous.Stdout
		node.ResetForRerun(step)
		// A manual execution does not replenish the automatic retry budget.
		node.SetRetryCount(previous.RetryCount)
		node.SetRetriedAt(previous.RetriedAt)
		node.mu.Lock()
		node.retryLog = strings.TrimSuffix(stdout, filepath.Ext(stdout))
		node.bypassPreconditions = false
		node.continueOnStart = -1 // no new output until preparation succeeds
		node.continueOnDecision = nil
		node.cmd = nil
		node.cmdReturned = false
		node.done.Store(false)
		node.mu.Unlock()
		// A join waiting on another parent can still be NotStarted. It
		// loses the earlier waiver too, but only blocked nodes need a reset.
		blocked := dependents[:0]
		for _, child := range dependents {
			child.SetBypassPreconditions(false)
			if child.Status() == ir.NodeAborted {
				child.ClearState(child.Step())
				blocked = append(blocked, child)
			}
		}
		return node, blocked
	}
	return nil, nil
}
