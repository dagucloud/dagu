// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

// ClearInput with an empty Confirmation requests a preview only.
type ClearInput struct {
	Run                              ir.DAGRunRef
	AttemptID, StepName, ExecutionID string
	SourceStatus                     ir.Status
	IncludeDownstream                bool
	Confirmation                     string
}

type ClearResult struct {
	Clear, Recheck, Keep []string
	AttemptID            string
	Confirmation, Error  string
}

const clearUnavailable = "This execution is no longer available to clear. Refresh the run."

type clearRequest struct {
	ctx   context.Context
	input ClearInput
	reply chan ClearResult
}

// Clear hands a request directly to the graph loop. There is no pending work
// if the owner has already started finalizing the run.
func (r *Runner) Clear(ctx context.Context, input ClearInput) ClearResult {
	r.mu.RLock()
	requests, done := r.clearRequests, r.stepsDone
	r.mu.RUnlock()
	if requests == nil || done == nil || input.SourceStatus != ir.Running {
		return ClearResult{Error: clearUnavailable}
	}
	req := clearRequest{ctx, input, make(chan ClearResult, 1)}
	select {
	case requests <- req:
		return <-req.reply
	case <-done:
	case <-ctx.Done():
	}
	return ClearResult{Error: clearUnavailable}
}

// Only the graph loop owns these sets. A terminal status can be visible
// before teardown, metrics and the completion notification have finished.
type clearGraph struct {
	declared                   map[*Node]ir.Step
	active, finished, reopened map[*Node]bool
}

func newClearGraph(nodes []*Node, dir string) *clearGraph {
	g := &clearGraph{make(map[*Node]ir.Step), make(map[*Node]bool), make(map[*Node]bool), make(map[*Node]bool)}
	for _, n := range nodes {
		s := n.Step()
		if s.ExecutorConfig.IsCommand() && s.RepeatPolicy.RepeatMode == "" &&
			s.Approval == nil && s.Nodes == nil && s.Container == nil && s.HumanTask == nil &&
			s.SubDAG == nil && s.Foreach == nil && s.Parallel == nil && !s.Chat && !s.AskUser && len(s.WorkerSelector) == 0 {
			g.declared[n] = s
			n.historyDir = dir
			if n.State().ExecutionID != "" {
				g.finished[n] = true
			}
		}
	}
	return g
}

func (n *Node) beginExecution(attemptID string) func(context.Context, error) {
	id := uuid.NewString()
	n.Data.mu.Lock()
	n.inner.State.ExecutionID = id
	n.inner.State.ExecutionAttemptID = attemptID
	n.inner.State.ExecutionRetryLimit = n.retryPolicy.Limit
	n.Data.mu.Unlock()
	started := time.Now()
	return func(ctx context.Context, err error) {
		out, stderrEnd := n.outputs.logSizes()
		s := n.State()
		record := execution.Record{ID: id, Step: n.Name(), StartedAt: started, ExitCode: s.ExitCode, Failed: err != nil,
			Stdout: execution.Log{Path: s.Stdout, Start: s.StdoutStart, End: out},
			Stderr: execution.Log{Path: s.Stderr, Start: s.StderrStart, End: stderrEnd}}
		if err := n.history.Save(n.historyDir, record); err != nil {
			n.historyFailed = true
			logger.Error(ctx, "Failed to record command execution", tag.Error(err))
		}
		// An earlier missing invocation in this retry generation also makes
		// the final snapshot ineligible as a terminal Clear source.
		if n.historyFailed {
			n.Data.mu.Lock()
			n.inner.State.ExecutionID = ""
			n.inner.State.ExecutionAttemptID = ""
			n.Data.mu.Unlock()
		}
	}
}

type clearSelection struct {
	ClearResult
	reset, recorded []*Node
}

// The plan's adjacency lists include inferred edges and are immutable during
// execution. Every unfinished descendant can see all predecessor outputs,
// even through a completed step whose own values would be retained.
func (g *clearGraph) scope(p *Plan, in ClearInput) clearSelection {
	rejected := clearSelection{ClearResult: ClearResult{Error: clearUnavailable}}
	target := p.nodeByName[in.StepName]
	if target == nil || in.ExecutionID == "" || !g.finished[target] || target.State().ExecutionID != in.ExecutionID {
		return rejected
	}
	selection := clearSelection{ClearResult: ClearResult{Clear: []string{}, Keep: []string{}, Recheck: []string{}}}
	h := sha256.New()
	kept := make(map[int]bool)
	_, _ = fmt.Fprintf(h, "%q %q %q %q %t %d\n", in.Run.Name, in.Run.ID, in.AttemptID, in.StepName, in.IncludeDownstream, in.SourceStatus)
	for _, n := range append([]*Node{target}, p.reachableDescendants(target)...) {
		s := n.State()
		if _, ok := g.declared[n]; !ok || g.active[n] || s.Unsettled || s.Build != nil || s.SkippedByRetry || s.SkippedByNodeList || n.BypassPreconditions() {
			return rejected
		}
		name := n.Name()
		_, _ = fmt.Fprintf(h, "%q %d %q %q %d %d %v %t\n", name, s.Status, s.ExecutionID, s.ExecutionAttemptID, s.RetryCount, s.ExecutionRetryLimit, s.Error, s.StaleInputs)
		switch s.Status {
		case ir.NodeSucceeded, ir.NodeFailed:
			if !g.finished[n] || s.ExecutionID == "" || n.historyFailed {
				return rejected
			}
			selection.recorded = append(selection.recorded, n)
			if n != target && !in.IncludeDownstream {
				kept[n.id] = true
				selection.Keep = append(selection.Keep, name)
				continue
			}
			selection.Clear = append(selection.Clear, name)
		case ir.NodeAborted, ir.NodeSkipped, ir.NodeNotStarted:
			if n == target || s.ExecutionID != "" || (s.Status != ir.NodeNotStarted && s.BlockReason() == "") {
				return rejected
			}
			selection.Recheck = append(selection.Recheck, name)
		case ir.NodeRunning, ir.NodePartiallySucceeded, ir.NodeWaiting, ir.NodeRejected, ir.NodeRetrying:
			return rejected
		default:
			return rejected
		}
		selection.reset = append(selection.reset, n)
	}
	// The first unfinished step beyond a retained result could read both
	// generations. Unfinished siblings on separate paths are safe.
	for _, n := range selection.reset {
		for _, parent := range p.DependencyMap[n.id] {
			if kept[parent] {
				selection.Error = "Unfinished steps could read mixed or missing outputs. Select Include downstream."
				return selection
			}
		}
	}
	// A later Clear may start below a retained result. Bind every external
	// input the runner can read, including ancestors beyond direct parents.
	seen := make(map[int]bool)
	for _, n := range selection.reset {
		seen[n.id] = true
	}
	queue := slices.Clone(selection.reset)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, id := range p.DependencyMap[n.id] {
			if seen[id] {
				continue
			}
			seen[id] = true
			parent := p.nodeByID[id]
			s := parent.State()
			if s.StaleInputs || p.hasNewerInput(parent, s, in.AttemptID) {
				selection.Error = fmt.Sprintf("Inputs to %q changed. Clear it or an upstream step with Include downstream.", parent.Name())
				return selection
			}
			if g.active[parent] || s.Unsettled || (s.Status != ir.NodeSucceeded && s.Status != ir.NodeFailed && s.Status != ir.NodeSkipped && s.Status != ir.NodeAborted) {
				return rejected
			}
			_, _ = fmt.Fprintf(h, "input %q %d %q %q\n", parent.Name(), s.Status, s.ExecutionID, s.ExecutionAttemptID)
			queue = append(queue, parent)
		}
	}
	selection.Confirmation = fmt.Sprintf("%x", h.Sum(nil))
	return selection
}

// Older snapshots lack StaleInputs. A retained command cannot have read an
// input produced in this attempt or after the command started.
func (p *Plan) hasNewerInput(n *Node, state NodeState, attemptID string) bool {
	if state.ExecutionID == "" {
		return false
	}
	for _, id := range p.DependencyMap[n.id] {
		input := p.nodeByID[id].State()
		if input.ExecutionID == "" {
			continue
		}
		if attemptID != "" && input.ExecutionAttemptID == attemptID && state.ExecutionAttemptID != attemptID {
			return true
		}
		if !state.StartedAt.IsZero() && (input.StartedAt.After(state.StartedAt) || input.FinishedAt.After(state.StartedAt)) {
			return true
		}
	}
	return false
}

func (n *Node) markInputsStale() {
	n.Data.mu.Lock()
	n.inner.State.StaleInputs = true
	n.Data.mu.Unlock()
}

func (p *Plan) markRetained(sel clearSelection) {
	for _, name := range sel.Keep {
		p.nodeByName[name].markInputsStale()
	}
}

func (g *clearGraph) handle(ctx context.Context, r *Runner, p *Plan, req clearRequest) ClearResult {
	rejected := ClearResult{Error: clearUnavailable}
	if ctx.Err() != nil || req.ctx.Err() != nil || r.isCanceled() || r.isFailed() || p.CheckFinished() {
		return rejected
	}
	sel := g.scope(p, req.input)
	if sel.Error != "" || req.input.Confirmation == "" {
		return sel.ClearResult
	}
	if sel.Confirmation != req.input.Confirmation {
		return rejected
	}
	// The immutable records were written at invocation end. Check the entire
	// group before acquiring the plan lock or changing any state.
	for _, n := range sel.recorded {
		s := n.State()
		dir := r.attemptDir
		if s.ExecutionAttemptID != req.input.AttemptID {
			if r.historyDirectory == nil {
				return rejected
			}
			dir = r.historyDirectory(ctx, s.ExecutionAttemptID)
			if dir == "" {
				return rejected
			}
		}
		record, err := r.history.Read(dir, n.Name(), s.ExecutionID)
		if err != nil || record.Stdout.Path != s.Stdout || record.Stderr.Path != s.Stderr || record.Verify() != nil {
			return ClearResult{Error: "Execution history unavailable. No steps were cleared."}
		}
	}
	if stopped, err := r.checkClearStop(ctx); stopped || err != nil {
		return rejected
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil || req.ctx.Err() != nil || r.canceled != 0 || r.failed != 0 || p.cancelRequested || !p.finishedAt.IsZero() || !p.isRunningLocked() {
		return rejected
	}
	current := g.scope(p, req.input)
	if current.Confirmation != sel.Confirmation {
		return rejected
	}
	p.markRetained(current)
	for _, n := range current.reset {
		if g.finished[n] && n.State().ExecutionID != "" {
			if n.State().ExecutionAttemptID == req.input.AttemptID {
				if n.Status() == ir.NodeSucceeded {
					r.metrics.completedNodes--
				} else {
					r.metrics.failedNodes--
				}
			}
			r.forgetStepFailure(n)
		}
		delete(g.finished, n)
		g.reopened[n] = true
		// A live Clear adds work to a narrowed step retry. A fresh upstream
		// block must settle the run even if the retry did not select this node.
		if p.retrySelection != nil {
			p.retrySelection[n.id] = struct{}{}
		}
		n.resetForClear(g.declared[n])
	}
	current.AttemptID = req.input.AttemptID
	return current.ClearResult
}

func (n *Node) resetForClear(step ir.Step) {
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.State()
	if old.ExecutionID != "" {
		n.generation = old.ExecutionID
		step.RetryPolicy.Limit = old.ExecutionRetryLimit
		step.RetryPolicy.LimitStr = ""
	}
	n.clearStateForRetry(step)
	n.Data.mu.Lock()
	n.inner.State.RetryCount = old.RetryCount
	n.inner.State.RetriedAt = old.RetriedAt
	n.inner.State.ApprovalInputs = old.ApprovalInputs
	n.inner.State.ApprovedAt = old.ApprovedAt
	n.inner.State.ApprovedBy = old.ApprovedBy
	n.inner.State.ApprovedByID = old.ApprovedByID
	n.inner.State.RejectedAt = old.RejectedAt
	n.inner.State.RejectedBy = old.RejectedBy
	n.inner.State.RejectedByID = old.RejectedByID
	n.inner.State.RejectionReason = old.RejectionReason
	n.Data.mu.Unlock()
	n.outputs = OutputCoordinator{}
	n.cmd = nil
	n.cmdReturned = false
	n.done.Store(false)
	n.cmdEvaluated.Store(false)
	n.continueOnDecision = nil
}

func (r *Runner) dispatchCleared(ctx context.Context, p *Plan, n *Node) bool {
	stopped, err := r.checkClearStop(ctx)
	if stopped || err != nil {
		r.setCanceled()
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil || p.cancelRequested {
		n.SetStatus(ir.NodeAborted)
		return false
	}
	n.SetStatus(ir.NodeRunning)
	return true
}

func ClearableDAG(dag *ir.DAG) bool {
	return (dag.Type == "" || dag.Type == ir.TypeGraph || dag.Type == ir.TypeChain) && !dag.RestartPolicy.Enabled() && dag.Container == nil && dag.SSH == nil && len(dag.WorkerSelector) == 0
}

func NewClearPlan(nodes []*Node) (*Plan, error) {
	p, err := NewPlanFromNodes(nodes...)
	if err != nil {
		return nil, err
	}
	p.cleared = true
	for _, n := range nodes {
		n.continueOnDecision = n.State().ContinueDecision
		n.outputs.stdoutFileName = n.State().Stdout
	}
	return p, nil
}

// PrepareClear operates on a detached plan restored from the source attempt.
// A missing log or incomplete checkpoint invalidates the whole selection.
func (p *Plan) PrepareClear(in ClearInput, dirs map[string]string, history execution.History) ClearResult {
	g := newClearGraph(p.nodes, "")
	sel := g.scope(p, in)
	if sel.Error != "" {
		return sel.ClearResult
	}
	rejected := ClearResult{Error: clearUnavailable}
	if in.Confirmation != "" && sel.Confirmation != in.Confirmation {
		return rejected
	}
	for _, n := range p.nodes {
		s := n.State()
		switch s.Status {
		case ir.NodeNotStarted:
			if !slices.Contains(sel.reset, n) {
				return rejected
			}
		case ir.NodeSucceeded, ir.NodeFailed:
			if _, ok := g.declared[n]; !ok || s.ExecutionID == "" || dirs[s.ExecutionAttemptID] == "" {
				return rejected
			}
			record, err := history.Read(dirs[s.ExecutionAttemptID], n.Name(), s.ExecutionID)
			if err != nil || record.Stdout.Path != s.Stdout || record.Stderr.Path != s.Stderr || record.Verify() != nil {
				return ClearResult{Error: "Execution history unavailable. No steps were cleared."}
			}
			n.SetExitCode(record.ExitCode)
			if s.Status == ir.NodeFailed && len(n.ContinueOn().ExitCode) > 0 && s.ContinueDecision == nil {
				n.ShouldContinue(context.Background())
			}
		case ir.NodeSkipped, ir.NodeAborted:
			if s.ExecutionID != "" {
				return rejected
			}
		case ir.NodeRunning, ir.NodePartiallySucceeded, ir.NodeWaiting, ir.NodeRejected, ir.NodeRetrying:
			return rejected
		default:
			return rejected
		}
	}
	if in.Confirmation != "" {
		p.markRetained(sel)
		for _, n := range sel.reset {
			n.resetForClear(g.declared[n])
		}
	}
	return sel.ClearResult
}

type stepFailure struct {
	node *Node
	err  error
}

func (r *Runner) recordStepFailure(n *Node, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.failures) == 0 && r.lastError != nil {
		r.failures = append(r.failures, stepFailure{nil, r.lastError})
	}
	r.failures = append(r.failures, stepFailure{n, err})
	r.lastError = err
}

// Called with r.mu held. Errors can share a sentinel, notably timeouts.
func (r *Runner) forgetStepFailure(n *Node) {
	if len(r.failures) == 0 {
		return
	}
	r.failures = slices.DeleteFunc(r.failures, func(f stepFailure) bool { return f.node == n })
	r.lastError = nil
	if len(r.failures) > 0 {
		r.lastError = r.failures[len(r.failures)-1].err
	}
}
