// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

type graphLiveRetries struct {
	calls chan liveRetryCall
	done  chan struct{}
}

type liveRetryCall struct {
	ctx      context.Context
	delivery dagrun.LiveRetryDelivery
	reply    chan error
}

// ReceiveLiveRetry hands a claimed request to the graph loop. The channel is
// unbuffered so a request cannot survive the loop that could act on it.
func (r *Runner) ReceiveLiveRetry(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
	port := r.liveRetries.Load()
	if port == nil {
		return errors.New(dagrun.LiveRetryOwnerGone)
	}
	call := liveRetryCall{ctx, delivery, make(chan error, 1)}
	select {
	case port.calls <- call:
	case <-port.done:
		return errors.New(dagrun.LiveRetryOwnerGone)
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-call.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) applyLiveRetry(ctx context.Context, plan *Plan, call liveRetryCall, active map[*Node]bool, enqueue func(*Node), retries map[*Node]dagrun.LiveRetry) error {
	req := call.delivery.Request
	if r.isCanceled() || plan.isCancelRequested() || ctx.Err() != nil || r.isTimeout(plan.StartAt()) {
		return errors.New("the DAG-run is stopping")
	}
	name := req.Path.RootStep()
	node := plan.GetNodeByName(name)
	if node == nil || node.Step().SubDAG == nil || node.Step().Nodes != nil || node.Step().RepeatPolicy.RepeatMode != "" {
		return fmt.Errorf("step %q does not support a live child retry", name)
	}

	// Recheck stops at the actual decision, including after an executor queues
	// the request behind an earlier completion.
	accept := call.delivery.Accept
	call.delivery.Accept = func(requestCtx context.Context) error {
		if r.isCanceled() || plan.isCancelRequested() || ctx.Err() != nil || r.isTimeout(plan.StartAt()) {
			return errors.New("the DAG-run is stopping")
		}
		return accept(requestCtx)
	}

	state := node.State()
	if state.Status == ir.NodeRunning {
		return node.retryLiveChild(call.ctx, call.delivery)
	}
	if active[node] || !state.Status.IsDone() {
		return fmt.Errorf("step %q is still completing or has a retry pending", name)
	}
	hop, _ := req.Path.Current()
	found := false
	for _, child := range state.SubRuns {
		if child.DAGRunID == hop.RunID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("step %q no longer references child %s", name, hop.RunID)
	}

	descendants := plan.reachableDescendants(node)
	if err := checkLiveRetryDependents(node, descendants, active); err != nil {
		return err
	}
	if err := call.delivery.Accept(call.ctx); err != nil {
		return err
	}

	steps := stepsByName(runctx.GetContext(ctx).DAG)
	node.resetForLiveRetry(steps[name])
	for _, downstream := range descendants {
		if abortedByUpstream(downstream.State()) {
			downstream.resetForLiveRetry(steps[downstream.Name()])
		}
	}
	r.mu.Lock()
	if state.Error != nil && r.lastError != nil && (errors.Is(r.lastError, state.Error) || errors.Is(state.Error, r.lastError)) {
		r.lastError = nil
		for _, other := range plan.Nodes() {
			state := other.State()
			if state.Error == nil {
				continue
			}
			selected := plan.inRetrySelection(other)
			if state.Status == ir.NodeAborted && (selected || plan.preserveRetryFailures) && !abortedByUpstream(state) {
				r.lastError = state.Error
				break
			}
			if state.Status == ir.NodeFailed && selected && r.lastError == nil {
				r.lastError = state.Error
			}
		}
	}
	r.mu.Unlock()
	retries[node] = req
	enqueue(node)
	if call.delivery.Confirm != nil {
		return call.delivery.Confirm(ctx)
	}
	return nil
}

// CheckLiveRetryDependents checks a finished intermediate run using its
// persisted graph. The retry plan repeats the check after adding build edges.
func (p *Plan) CheckLiveRetryDependents(stepName string) error {
	node := p.GetNodeByName(stepName)
	if node == nil {
		return fmt.Errorf("step %q is missing from the run", stepName)
	}
	return checkLiveRetryDependents(node, p.reachableDescendants(node), nil)
}

func checkLiveRetryDependents(node *Node, descendants []*Node, active map[*Node]bool) error {
	for _, downstream := range descendants {
		state := downstream.State()
		if active[downstream] || !state.StartedAt.IsZero() ||
			(state.Status != ir.NodeNotStarted && !abortedByUpstream(state)) {
			return fmt.Errorf("step %q already used the result of %q; retry after the root DAG-run finishes", downstream.Name(), node.Name())
		}
	}
	return nil
}

func abortedByUpstream(state NodeState) bool {
	// Persisted step errors are restored from text in a new attempt.
	return state.Status == ir.NodeAborted && state.Error != nil &&
		(state.Error.Error() == ErrUpstreamFailed.Error() || state.Error.Error() == ErrUpstreamAborted.Error())
}

func (n *Node) resetForLiveRetry(step ir.Step) {
	n.ResetForRerun(step)
	n.done.Store(false)
}

func (n *Node) retryLiveChild(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
	n.mu.RLock()
	cmd, ok := n.cmd.(interface {
		RetryLiveChild(context.Context, dagrun.LiveRetryDelivery) error
	})
	returned := n.cmdReturned
	n.mu.RUnlock()
	if !ok || returned {
		return fmt.Errorf("step %q has no running parallel executor", n.Name())
	}
	return cmd.RetryLiveChild(ctx, delivery)
}

// liveRetryContext scopes retry options to the selected child route. In
// particular, the owner retains its own trigger actor and retry path.
func liveRetryContext(ctx context.Context, req dagrun.LiveRetry) context.Context {
	ctx = runctx.WithLiveRetryOptions(ctx, req)
	run := runctx.GetContext(ctx)
	run.RetryPath = req.Path
	run.RetryPath.Live = true
	return runctx.WithContext(ctx, run)
}
