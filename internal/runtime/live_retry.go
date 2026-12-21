// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

type liveRetryRequest struct {
	ctx           context.Context
	step, failure string
	accepted      chan bool
}

// LiveRetries returns the current one-use failure IDs, keyed by step name.
func (r *Runner) LiveRetries() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.canceled != 0 || r.failed != 0 {
		return nil
	}
	return maps.Clone(r.liveRetries)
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
	select {
	case accepted := <-req.accepted:
		return accepted
	case <-ctx.Done():
		return false
	}
}

func (r *Runner) offerLiveRetry(ctx context.Context, plan *Plan, node *Node, queued map[*Node]bool) {
	step, state := node.Step(), node.State()
	if !step.ExecutorConfig.IsCommand() || step.RepeatPolicy.RepeatMode != "" || step.Nodes != nil || step.Container != nil || step.Approval != nil || state.Build != nil || state.Unsettled || state.ExitCode <= 0 {
		return
	}
	if _, ok := errors.AsType[*exec.ExitError](state.Error); !ok || node.ShouldContinue(ctx) {
		return
	}
	if _, safe := blockedDependents(plan, node, queued); !safe {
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
func blockedDependents(plan *Plan, target *Node, queued map[*Node]bool) ([]*Node, bool) {
	seen := map[int]bool{target.id: true}
	work := []*Node{target}
	var blocked []*Node
	for len(work) > 0 {
		n := work[0]
		work = work[1:]
		for _, id := range plan.Dependents(n.id) {
			if seen[id] {
				continue
			}
			seen[id] = true
			child := plan.GetNode(id)
			s := child.State()
			if queued[child] || !s.StartedAt.IsZero() || s.DoneCount != 0 {
				return nil, false
			}
			if s.Status == ir.NodeAborted && (s.Error == ErrUpstreamFailed || s.Error == ErrUpstreamAborted) {
				blocked = append(blocked, child)
			} else if s.Status != ir.NodeNotStarted {
				return nil, false
			}
			work = append(work, child)
		}
	}
	return blocked, true
}

func (r *Runner) acceptLiveRetry(ctx context.Context, plan *Plan, req liveRetryRequest, queued map[*Node]bool) (*Node, []*Node) {
	node := plan.GetNodeByName(req.step)
	if node == nil || node.Status() != ir.NodeFailed {
		return nil, nil
	}
	blocked, safe := blockedDependents(plan, node, queued)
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
		if r.lastErrorNode == node {
			r.lastError, r.lastErrorNode = nil, nil
			for _, other := range plan.nodes {
				if other != node && other.Status() == ir.NodeFailed && other.Error() != nil {
					r.lastError, r.lastErrorNode = other.Error(), other
					break
				}
			}
		}
		stdout := node.State().Stdout
		node.ResetForRerun(step)
		node.mu.Lock()
		node.retryLog = strings.TrimSuffix(stdout, filepath.Ext(stdout))
		node.continueOnDecision = nil
		node.cmd = nil
		node.cmdReturned = false
		node.done.Store(false)
		node.mu.Unlock()
		for _, child := range blocked {
			child.ClearState(child.Step())
		}
		return node, blocked
	}
	return nil, nil
}
