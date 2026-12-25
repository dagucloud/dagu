// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// changedNode is a step that a decision or a message changes.
type changedNode struct {
	*Node
	previous NodeState
	next     NodeState
}

// rewound reports that the step runs again, and not that it is settled.
func (c changedNode) rewound() bool {
	return c.next.Status == ir.NodeNotStarted
}

// answerDecision settles the waiting node as cmd asks, or gives it the message or
// the answer of cmd, answers cmd, and queues the steps that can start then.
func (r *Runner) answerDecision(ctx context.Context, plan *Plan, node *Node, cmd dagrun.Command, progressCh chan ProgressUpdate, enqueue func(*Node)) error {
	if node.Status() != ir.NodeWaiting || cmd.Target.Failure != ir.FailureID(r.attemptID, node.State().Epoch) {
		return r.saveAnswer(ctx, cmd, dagrun.RefusedStale, "")
	}
	states, err := r.decide(cmd, plan.NodeData())
	if err != nil {
		// The sender reads the reason from the status, like that of a parked run.
		logger.Info(ctx, "Step not decided", tag.Step(node.Name()), tag.Error(err))
		return r.saveAnswer(ctx, cmd, dagrun.RefusedStale, "")
	}
	graph := plan.runGraph(ctx)
	changed := make([]changedNode, 0, len(states))
	for _, id := range graph.order {
		next, ok := states[graph.steps[id].name]
		if !ok {
			continue
		}
		c := changedNode{Node: plan.nodeByID[id], next: next}
		c.previous = c.State()
		switch state := graph.state[id]; {
		case state.started && state.outcome == outcomeNone:
			return errStepNotEnded
		case c.rewound() && c.previous.Build != nil:
			return r.saveAnswer(ctx, cmd, dagrun.RefusedUnsupported, c.Name())
		}
		changed = append(changed, c)
	}

	graphState := maps.Clone(graph.state)
	plan.decide(graph, changed)
	if err := r.saveAnswer(ctx, cmd, "", ""); err != nil {
		plan.mu.Lock()
		defer plan.mu.Unlock()
		graph.state = graphState
		for _, c := range changed {
			c.setState(c.previous)
		}
		return err
	}
	for _, c := range changed {
		if !c.rewound() {
			r.mu.Lock()
			r.countEnd(c.next.Status, 1)
			r.mu.Unlock()
			r.processCompletedNode(ctx, plan, c.Node, enqueue)
			continue
		}
		r.resetDecided(ctx, c)
		if graph.state[c.id].ready {
			enqueue(c.Node)
		}
	}
	reportProgress(ctx, progressCh, ProgressUpdate{Node: node, Restored: true})
	return nil
}

// decide gives the changed steps their new states, all at once to a reader of p.
func (p *Plan) decide(graph *runGraph, changed []changedNode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var rewound []int
	for _, c := range changed {
		c.setState(c.next)
		if c.rewound() {
			rewound = append(rewound, c.id)
		}
	}
	graph.rewind(rewound)
	for _, id := range rewound {
		p.nodeByID[id].showBlocked(graph.state[id])
	}
}

// resetDecided removes what the earlier executions of a rewound step left in the
// runner, which its state does not hold.
func (r *Runner) resetDecided(ctx context.Context, c changedNode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !c.previous.StartedAt.IsZero() {
		// Only a step that ran was counted.
		r.countEnd(c.previous.Status, -1)
	}
	r.forgetNodeError(c.Node)
	c.SetStep(declaredStep(ctx, c.Name(), c.Node))
	c.retryPolicy = RetryPolicy{}
	c.resumesRetry = false
	c.SetBypassPreconditions(false)
	c.forgetExecution()
}
