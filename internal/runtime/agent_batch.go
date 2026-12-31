// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
)

type agentActionExecution struct {
	decision agentloop.Decision
	node     *Node
	ctx      context.Context
	attempt  int
}

// runAgentActionBatch runs independent actions from one model turn together.
func (r *Runner) runAgentActionBatch(
	ctx context.Context,
	plan *Plan,
	state *agentloop.State,
	decisions []agentloop.Decision,
	progressCh chan ProgressUpdate,
) (suspended bool, err error) {
	state.Nudges = 0
	executions := make([]agentActionExecution, len(decisions))

	// Every batch member enters Running before variables are resolved. This
	// keeps sibling outputs out of the predecessor scope for the whole batch.
	for i := range decisions {
		decision := decisions[i]
		node := plan.GetNodeByName(decision.Step)
		prepareAgentActionNode(ctx, node, &decision)
		executions[i] = agentActionExecution{
			decision: decision,
			node:     node,
			attempt:  state.RecordStepRun(decision.Step),
		}
		logger.Info(ctx, "Agent running action", tag.Step(decision.Step))
		node.start(false)
	}

	r.runAgentActions(ctx, plan, executions, progressCh)

	for i := range executions {
		execution := &executions[i]
		recordActionEvent(ctx, state, execution.decision.ToolCallID,
			execution.decision.Step, execution.attempt, execution.node)
		if execution.node.State().Status == ir.NodeWaiting {
			suspended = true
		}
	}

	if suspended {
		pending := make([]agentloop.PendingAction, len(executions))
		for i := range executions {
			pending[i] = pendingAction(plan, &executions[i].decision)
		}
		state.SetPendingBatch(pending)
		return true, nil
	}

	for i := range executions {
		execution := &executions[i]
		state.Append(observe(ctx, execution.node, execution.decision.ToolCallID))
	}
	return false, nil
}

// pendingAction records the tool call of decision, whose action waits.
func pendingAction(plan *Plan, decision *agentloop.Decision) agentloop.PendingAction {
	pending := agentloop.PendingAction{
		ToolCallID: decision.ToolCallID,
		ToolName:   decision.ToolName,
		Step:       decision.Step,
	}
	if args, err := json.Marshal(decision.Args); err == nil {
		pending.ArgsMasked = plan.GetNodeByName(ir.AgentStepName).outputs.masksArguments(string(args))
	}
	return pending
}

// errActionArgsMasked fails a call that has to run again with arguments that
// were not saved, as they hold a secret.
var errActionArgsMasked = errors.New("the inputs hold a secret, so they were not saved for another run; choose the action again")

// continueAgentActions runs the pending actions that have to run again before
// the agent gets their results: a person sent a message or a push-back, or
// acted on a child run, or a retry reset the action. A question of the agent
// itself is not run, since only the agent can ask it again.
func (r *Runner) continueAgentActions(
	ctx context.Context,
	plan *Plan,
	state *agentloop.State,
	pending []agentloop.PendingAction,
	progressCh chan ProgressUpdate,
) {
	var executions []agentActionExecution
	for _, action := range pending {
		node := plan.GetNodeByName(action.Step)
		if node == nil || action.Step == ir.AskUserStepName || node.State().Status != ir.NodeNotStarted {
			continue
		}
		if action.ArgsMasked && node.Step().SubDAG != nil {
			node.MarkError(errActionArgsMasked)
			r.finishNode(node, nil)
			r.report(ctx, progressCh, node)
			continue
		}
		decision := agentloop.Decision{
			ToolCallID: action.ToolCallID, Step: action.Step, Args: state.ActionArgs(action),
		}
		prepareAgentActionNode(ctx, node, &decision)
		if node.Step().TalksWithPerson() {
			node.stashChatOutputs()
		}
		logger.Info(ctx, "Agent continuing action", tag.Step(action.Step))
		node.start(inChildRerun(ctx, node))
		executions = append(executions, agentActionExecution{decision: decision, node: node})
	}
	r.runAgentActions(ctx, plan, executions, progressCh)
	for _, execution := range executions {
		state.ContinueEvent(actionEvent(ctx, execution.decision.ToolCallID, execution.decision.Step, execution.node))
	}
}

// runAgentActions runs the started actions of executions together, within the
// limit of active steps. It aborts those that a stop of the run kept from
// running. The outcome of an action is an observation of the agent, not an
// error of the run.
func (r *Runner) runAgentActions(
	ctx context.Context,
	plan *Plan,
	executions []agentActionExecution,
	progressCh chan ProgressUpdate,
) {
	runnable := make([]*agentActionExecution, 0, len(executions))
	for i := range executions {
		execution := &executions[i]
		actionCtx, setupErr := r.setupVariables(ctx, plan, execution.node)
		if setupErr != nil {
			r.failNode(ctx, plan, execution.node, preferMaskedRead(actionCtx, execution.node, setupErr))
			r.report(ctx, progressCh, execution.node)
			continue
		}
		execution.ctx = actionCtx
		runnable = append(runnable, execution)
	}

	var wg sync.WaitGroup
	limit := r.maxActiveRuns
	if limit <= 0 || limit > len(runnable) {
		limit = len(runnable)
	}
	semaphore := make(chan struct{}, limit)
	firstUnstarted := len(runnable)
	for i, execution := range runnable {
		if r.isCanceled() {
			firstUnstarted = i
			break
		}
		semaphore <- struct{}{}
		if r.isCanceled() {
			<-semaphore
			firstUnstarted = i
			break
		}
		wg.Add(1)
		go func(execution *agentActionExecution) {
			defer wg.Done()
			defer func() { <-semaphore }()
			r.executeAgentAction(execution.ctx, plan, execution.node, progressCh)
		}(execution)
	}
	wg.Wait()
	for _, execution := range runnable[firstUnstarted:] {
		execution.node.Cancel()
		r.report(ctx, progressCh, execution.node)
	}
	r.setLastError(nil)
}

func prepareAgentActionNode(ctx context.Context, node *Node, decision *agentloop.Decision) {
	step := declaredStep(ctx, decision.Step, node)
	if node.State().Status != ir.NodeNotStarted {
		previous := node.State().SubRuns
		archived := node.State().SubRunsRepeated
		node.ResetForRerun(step)
		node.SetRepeated(true)
		node.AddSubRunsRepeated(archived...)
		node.AddSubRunsRepeated(previous...)
	}
	if step.SubDAG != nil {
		params := agentloop.MergeParams(
			step.SubDAG.Params, decision.Args, agentloop.PinnedParams(step))
		node.SetSubDAG(ir.SubDAG{Name: step.SubDAG.Name, Params: params})
	}
}
