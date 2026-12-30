// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

var (
	ErrCyclicPlan  = errors.New("cyclic plan detected")
	ErrMissingNode = errors.New("missing node in execution plan")
)

// Plan represents a plan of execution for a set of steps. Graph mutation is
// confined to planning before execution starts.
type Plan struct {
	startedAt       time.Time
	finishedAt      time.Time
	cancelRequested bool

	// Graph structure (immutable after planning)
	nodes         []*Node
	nodeByID      map[int]*Node
	nodeByName    map[string]*Node
	inferredEdges map[[2]int]struct{}
	stepRetry     *stepRetrySelection
	// retrySelection holds the steps a step retry selected. It is nil for every
	// other plan, which sets out to run all of its steps.
	retrySelection map[int]struct{}
	// graph decides which steps can start. Only the graph loop uses it.
	graph *runGraph

	// Adjacency lists (immutable after planning; exposed for unit tests)
	DependencyMap map[int][]int // node ID -> list of dependency node IDs (upstream)
	DependantMap  map[int][]int // node ID -> list of dependent node IDs (downstream)

	mu sync.RWMutex
}

type stepRetrySelection struct {
	targetID            int
	resetIDs            map[int]struct{}
	bypassPreconditions bool
	// steps holds the restored DAG steps that reset descendants reopen from.
	steps map[string]ir.Step
}

// NewPlan creates a new execution plan from the given steps.
// It builds the graph, validates it (checking for cycles), and returns the plan.
func NewPlan(steps ...ir.Step) (*Plan, error) {
	p := &Plan{
		nodeByID:      make(map[int]*Node),
		nodeByName:    make(map[string]*Node),
		inferredEdges: make(map[[2]int]struct{}),
		DependencyMap: make(map[int][]int),
		DependantMap:  make(map[int][]int),
		nodes:         make([]*Node, 0, len(steps)),
		startedAt:     time.Now(),
	}

	// Initialize nodes
	for _, step := range steps {
		node := &Node{Data: newSafeData(NodeData{Step: step})}
		node.Init()
		p.addNode(node)
	}

	// Build edges
	if err := p.buildEdges(); err != nil {
		return nil, err
	}

	return p, nil
}

// RetryPlanOptions configures a default retry plan.
type RetryPlanOptions struct {
	// Resume continues a run that waited. It keeps every step that has ended,
	// however it ended. A retry leaves this false.
	Resume bool
}

// CreateRetryPlan creates a new execution plan for retrying specific nodes.
func CreateRetryPlan(ctx context.Context, dag *ir.DAG, nodes ...*Node) (*Plan, error) {
	return CreateRetryPlanWithOptions(ctx, dag, RetryPlanOptions{}, nodes...)
}

// CreateRetryPlanWithOptions creates a default retry plan with explicit
// checkpoint-resume behavior.
func CreateRetryPlanWithOptions(ctx context.Context, dag *ir.DAG, opts RetryPlanOptions, nodes ...*Node) (*Plan, error) {
	p := &Plan{
		nodeByID:      make(map[int]*Node),
		nodeByName:    make(map[string]*Node),
		inferredEdges: make(map[[2]int]struct{}),
		DependencyMap: make(map[int][]int),
		DependantMap:  make(map[int][]int),
		nodes:         make([]*Node, 0, len(nodes)),
		startedAt:     time.Now(),
	}

	steps := stepsByName(dag)

	if err := rebindRetryNodesToSteps(nodes, steps); err != nil {
		return nil, err
	}

	// Initialize nodes
	for _, node := range nodes {
		node.Init()
		p.addNode(node)
	}

	// Build edges
	if err := p.buildEdges(); err != nil {
		return nil, err
	}

	// Setup retry state
	if err := p.setupRetry(ctx, steps, opts); err != nil {
		return nil, err
	}

	return p, nil
}

// NewPlanFromNodes creates a plan from existing nodes without modifying their states.
func NewPlanFromNodes(nodes ...*Node) (*Plan, error) {
	p := &Plan{
		nodeByID:      make(map[int]*Node),
		nodeByName:    make(map[string]*Node),
		inferredEdges: make(map[[2]int]struct{}),
		DependencyMap: make(map[int][]int),
		DependantMap:  make(map[int][]int),
		nodes:         make([]*Node, 0, len(nodes)),
		startedAt:     time.Now(),
	}

	for _, node := range nodes {
		node.Init()
		p.addNode(node)
	}

	if err := p.buildEdges(); err != nil {
		return nil, err
	}

	return p, nil
}

// StepRetryPlanOptions configures a targeted step retry plan.
type StepRetryPlanOptions struct {
	// IncludeDownstream resets the selected step and every reachable descendant.
	// Unrelated branches keep their existing status.
	IncludeDownstream bool
	// IncludeBlocked resets the same descendants, as a retry while the root run
	// is running does in each ended run on its path. BypassPreconditions does not
	// apply to them.
	IncludeBlocked bool
	// BypassPreconditions skips the step preconditions of the selected step, and
	// with IncludeDownstream those of the descendants.
	BypassPreconditions bool
	// ContinuesCall goes on with the execution of the selected step that waits on
	// a child run. A step that repeats stays at that execution.
	ContinuesCall bool
}

// CreateStepRetryPlan creates a new execution plan for retrying a specific step.
func CreateStepRetryPlan(dag *ir.DAG, nodes []*Node, stepName string) (*Plan, error) {
	return CreateStepRetryPlanWithOptions(dag, nodes, stepName, StepRetryPlanOptions{})
}

// CreateStepRetryPlanWithOptions creates a step retry plan with explicit options.
func CreateStepRetryPlanWithOptions(dag *ir.DAG, nodes []*Node, stepName string, opts StepRetryPlanOptions) (*Plan, error) {
	p := &Plan{
		nodeByID:      make(map[int]*Node),
		nodeByName:    make(map[string]*Node),
		inferredEdges: make(map[[2]int]struct{}),
		DependencyMap: make(map[int][]int),
		DependantMap:  make(map[int][]int),
		nodes:         make([]*Node, 0, len(nodes)),
		startedAt:     time.Now(),
	}

	steps := stepsByName(dag)

	if err := rebindRetryNodesToSteps(nodes, steps); err != nil {
		return nil, err
	}

	for _, node := range nodes {
		node.Init()
		p.addNode(node)
	}

	if err := p.buildEdges(); err != nil {
		return nil, err
	}

	targetNode := p.GetNodeByName(stepName)
	if targetNode == nil {
		return nil, fmt.Errorf("%w: %s", ErrMissingNode, stepName)
	}
	template, err := retryStepForNode(targetNode, steps)
	if err != nil {
		return nil, err
	}
	waited := targetNode.State()
	if !targetNode.reopenChat() {
		resetStepRetryNode(targetNode, template, waited.Status == ir.NodeRetrying)
	}
	if opts.ContinuesCall {
		// The execution was counted when it began to wait.
		targetNode.setDoneCount(max(waited.DoneCount-1, 0))
		targetNode.SetRepeated(waited.Repeated)
	}
	// Whoever retries this very step wants it to run.
	targetNode.setHold(nil)
	if opts.BypassPreconditions {
		targetNode.SetBypassPreconditions(true)
	}
	p.retrySelection = map[int]struct{}{targetNode.id: {}}

	if opts.IncludeDownstream || opts.IncludeBlocked {
		p.stepRetry = &stepRetrySelection{
			targetID:            targetNode.id,
			resetIDs:            p.retrySelection,
			bypassPreconditions: opts.BypassPreconditions && opts.IncludeDownstream,
			steps:               steps,
		}
		p.expandStepRetrySelection()
	}

	return p, nil
}

// resetStepRetryNode clears node for another run. It keeps the node's current
// step, which build planning may have resolved, but takes the human-task
// template so a reopened task resolves its prompt and artifacts again. A retry
// that resumes a retrying node keeps its retry budget and its execution count,
// which the repeat index and limit read. A step that calls a DAG keeps its child
// runs until it starts or the runner ends it, so that a retry that never gets
// there can be requested again for a step of a child.
func resetStepRetryNode(node *Node, template ir.Step, resumeRetry bool) {
	retryCount := node.GetRetryCount()
	doneCount := node.GetDoneCount()
	previous := node.State()
	step := node.Step()
	step.HumanTask = template.HumanTask
	clearNodeForRetry(node, step)
	if step.SubDAG != nil {
		node.keepChildRuns(previous)
	}
	node.SetRetryCount(retryCount)
	node.resumesRetry = resumeRetry
	if resumeRetry {
		node.setDoneCount(doneCount)
		return
	}
	node.retryPolicy = RetryPolicy{} // manual step retries start with a fresh retry budget
}

func (p *Plan) expandStepRetrySelection() {
	if p.stepRetry == nil {
		return
	}
	for _, node := range p.reachableDescendants(p.nodeByID[p.stepRetry.targetID]) {
		if _, reset := p.stepRetry.resetIDs[node.id]; reset {
			continue
		}
		// A later step runs again on the new result, so its child runs start over.
		previous := node.State()
		resetStepRetryNode(node, p.stepRetry.steps[node.Name()], false)
		node.restartSubRuns(previous)
		if p.stepRetry.bypassPreconditions {
			node.SetBypassPreconditions(true)
		}
		p.stepRetry.resetIDs[node.id] = struct{}{}
	}
	p.markSkippedSidePrerequisites(p.stepRetry.resetIDs)
}

func (p *Plan) finalizeStepRetrySelection() {
	p.expandStepRetrySelection()
	p.stepRetry = nil
}

// reachableDescendants returns nodes reachable from the given node through
// explicit dependency edges, excluding the node itself.
func (p *Plan) reachableDescendants(node *Node) []*Node {
	if node == nil {
		return nil
	}
	seen := map[int]struct{}{node.id: {}}
	var result []*Node
	queue := []int{node.id}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, id := range p.DependantMap[current] {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			desc := p.nodeByID[id]
			if desc == nil {
				continue
			}
			result = append(result, desc)
			queue = append(queue, id)
		}
	}
	return result
}

// markSkippedSidePrerequisites converts preserved ordinary skipped
// prerequisites of reset join descendants to SkippedByRetry so the runner
// can re-execute those descendants without treating the skipped side as a
// hard skip. A prerequisite that is not routed keeps its state, so routing
// still decides its descendants (Spec 040).
func (p *Plan) markSkippedSidePrerequisites(resetIDs map[int]struct{}) {
	for id := range resetIDs {
		for _, depID := range p.DependencyMap[id] {
			if _, reset := resetIDs[depID]; reset {
				continue
			}
			dep := p.nodeByID[depID]
			if dep == nil {
				continue
			}
			state := dep.State()
			if state.Status == ir.NodeSkipped && !state.SkippedByRetry && len(state.NotRoutedBy) == 0 {
				dep.SetSkippedByRetry(true)
			}
		}
	}
}

// IsAgent reports whether execution order is decided by an agent step
// rather than by dependency edges.
func (p *Plan) IsAgent() bool {
	_, ok := p.nodeByName[ir.AgentStepName]
	return ok
}

// CanStart reports whether a step of a stopped run can start.
func (p *Plan) CanStart(ctx context.Context) bool {
	return !p.IsAgent() && slices.ContainsFunc(p.nodes, func(node *Node) bool {
		// The stored run does not tell which steps build the inputs of a step.
		return p.runGraph(ctx).state[node.id].ready && len(node.Step().Inputs) == 0
	})
}

// addNode adds a node to the plan structures.
func (p *Plan) addNode(node *Node) {
	p.nodeByID[node.id] = node
	p.nodeByName[node.Name()] = node
	p.nodes = append(p.nodes, node)
}

// buildEdges populates dependency edges and validates acyclicity.
func (p *Plan) buildEdges() error {
	for _, node := range p.nodes {
		for _, depName := range node.Step().Depends {
			depNode, ok := p.nodeByName[depName]
			if !ok {
				return fmt.Errorf("%w: %s", ErrMissingNode, depName)
			}
			p.addEdge(depNode, node)
		}
	}

	if p.isCyclic() {
		return ErrCyclicPlan
	}
	for _, node := range p.nodes {
		for _, dep := range node.Step().InferredDepends {
			if err := p.AddInferredDependency(dep.Step, node.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

// rebindRetryNodesToSteps makes the restored DAG definition authoritative for
// retry execution. Persisted retry nodes carry mutable runtime state, but their
// embedded Step snapshots can be lossy because some nested config is excluded
// from JSON serialization for security reasons.
func rebindRetryNodesToSteps(nodes []*Node, steps map[string]ir.Step) error {
	for _, node := range nodes {
		if node == nil {
			continue
		}
		step, err := retryStepForNode(node, steps)
		if err != nil {
			return err
		}
		node.SetStep(withOpenedHumanTask(node, step))
	}
	return nil
}

// withOpenedHumanTask keeps the prompt and artifacts an opened human task was
// presented with, so they stay stable while the task carries across attempts.
func withOpenedHumanTask(node *Node, step ir.Step) ir.Step {
	opened := node.Step().HumanTask
	state := node.State()
	if step.HumanTask == nil || opened == nil ||
		(state.Status != ir.NodeWaiting && len(state.HumanTaskInput) == 0) {
		return step
	}
	step.HumanTask = opened
	return step
}

func retryStepForNode(node *Node, steps map[string]ir.Step) (ir.Step, error) {
	step, ok := steps[node.Name()]
	if !ok {
		return ir.Step{}, fmt.Errorf("%w: %s", ErrMissingNode, node.Name())
	}
	return step, nil
}

// addEdge adds a directed edge from 'from' to 'to'.
func (p *Plan) addEdge(from, to *Node) bool {
	if slices.Contains(p.DependencyMap[to.id], from.id) {
		return false
	}
	p.DependantMap[from.id] = append(p.DependantMap[from.id], to.id)
	p.DependencyMap[to.id] = append(p.DependencyMap[to.id], from.id)
	return true
}

// AddInferredDependency adds one data-derived dependency, from a matching
// build path or a step-output reference, before execution starts.
func (p *Plan) AddInferredDependency(producerName, consumerName string) error {
	producer := p.GetNodeByName(producerName)
	consumer := p.GetNodeByName(consumerName)
	if producer == nil {
		return fmt.Errorf("%w: %s", ErrMissingNode, producerName)
	}
	if consumer == nil {
		return fmt.Errorf("%w: %s", ErrMissingNode, consumerName)
	}
	edge := [2]int{producer.id, consumer.id}
	if !p.addEdge(producer, consumer) {
		return nil
	}
	p.inferredEdges[edge] = struct{}{}
	if p.isCyclic() {
		delete(p.inferredEdges, edge)
		p.DependantMap[producer.id] = removeNodeID(p.DependantMap[producer.id], consumer.id)
		p.DependencyMap[consumer.id] = removeNodeID(p.DependencyMap[consumer.id], producer.id)
		return ErrCyclicPlan
	}
	// Keep dependencies discovered during planning in run status snapshots.
	step := consumer.Step()
	if !slices.ContainsFunc(step.InferredDepends, func(dep ir.InferredDependency) bool {
		return dep.Step == producerName
	}) {
		step.InferredDepends = append(slices.Clip(step.InferredDepends), ir.InferredDependency{Step: producerName})
		consumer.SetStep(step)
	}
	return nil
}

func removeNodeID(ids []int, target int) []int {
	for idx, id := range ids {
		if id == target {
			return append(ids[:idx], ids[idx+1:]...)
		}
	}
	return ids
}

// IsInferredDependency reports whether an edge was derived from data rather
// than from depends.
// It may be called concurrently after planning is complete.
func (p *Plan) IsInferredDependency(producerID, consumerID int) bool {
	_, ok := p.inferredEdges[[2]int{producerID, consumerID}]
	return ok
}

// isCyclic checks for cycles in the graph using Kahn's algorithm.
func (p *Plan) isCyclic() bool {
	inDegrees := make(map[int]int)
	for id, deps := range p.DependencyMap {
		inDegrees[id] = len(deps)
	}

	var queue []int
	for _, node := range p.nodes {
		if inDegrees[node.id] == 0 {
			queue = append(queue, node.id)
		}
	}

	processedCount := 0
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		processedCount++

		for _, v := range p.DependantMap[u] {
			inDegrees[v]--
			if inDegrees[v] == 0 {
				queue = append(queue, v)
			}
		}
	}

	return processedCount != len(p.nodes)
}

// setupRetry resets the nodes to run again, which reruns tells, and their
// dependents.
func (p *Plan) setupRetry(ctx context.Context, steps map[string]ir.Step, opts RetryPlanOptions) error {
	toRetry := make(map[int]bool)
	nodeStatus := make(map[int]ir.NodeStatus)

	for _, node := range p.nodes {
		if !opts.Resume {
			node.reopenChat()
		}
		nodeStatus[node.id] = node.Status()
		toRetry[node.id] = false
	}

	var frontier []int
	for _, node := range p.nodes {
		if len(p.DependencyMap[node.id]) == 0 {
			frontier = append(frontier, node.id)
		}
	}

	for len(frontier) > 0 {
		var next []int
		for _, u := range frontier {
			if toRetry[u] || opts.reruns(nodeStatus[u]) {
				node := p.nodeByID[u]
				logger.Debug(ctx, "Clearing node state",
					tag.Step(node.Name()),
				)
				step, err := retryStepForNode(node, steps)
				if err != nil {
					return err
				}
				clearNodeForRetry(node, step)
				toRetry[u] = true
			}

			for _, v := range p.DependantMap[u] {
				if toRetry[u] {
					toRetry[v] = true
				}
				next = append(next, v)
			}
		}
		frontier = next
	}

	return nil
}

// reruns reports whether a step that the stopped run left with status runs again.
func (o RetryPlanOptions) reruns(status ir.NodeStatus) bool {
	switch status {
	case ir.NodeRunning, ir.NodeRetrying:
		// It did not finish: its process died before the run's status was repaired.
		return true
	case ir.NodeFailed, ir.NodePartiallySucceeded, ir.NodeAborted, ir.NodeRejected:
		return !o.Resume
	case ir.NodeNotStarted, ir.NodeSucceeded, ir.NodeSkipped, ir.NodeWaiting, ir.NodeOnHold:
	}
	return false
}

func clearNodeForRetry(node *Node, step ir.Step) {
	session := node.GetAgentSession()
	previousStatus := node.State().Status
	node.clearStateForRetry(step)
	if session == nil {
		return
	}
	if session.PromptSent && (previousStatus.IsDone() || session.State == ir.AgentSessionFailed || session.State == ir.AgentSessionAborted) {
		session.StartNewGeneration()
	} else {
		session.State = ir.AgentSessionStarting
		session.LastError = ""
	}
	node.SetAgentSession(session)
}

// --- Accessors ---

// IsRetrySelected reports whether this plan set out to run node.
func (p *Plan) IsRetrySelected(node *Node) bool {
	if p.retrySelection == nil {
		return true
	}
	_, selected := p.retrySelection[node.id]
	return selected
}

// Nodes returns a slice of all nodes in the plan.
func (p *Plan) Nodes() []*Node {
	p.mu.RLock()
	defer p.mu.RUnlock()
	// Return a copy to prevent modification of the underlying slice
	nodes := make([]*Node, len(p.nodes))
	copy(nodes, p.nodes)
	return nodes
}

// GetNode returns the node with the given ID.
func (p *Plan) GetNode(id int) *Node {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.nodeByID[id]
}

// GetNodeByName returns the node with the given name.
func (p *Plan) GetNodeByName(name string) *Node {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.nodeByName[name]
}

// Dependencies returns the IDs of the nodes that the given node depends on.
func (p *Plan) Dependencies(nodeID int) []int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	deps := p.DependencyMap[nodeID]
	result := make([]int, len(deps))
	copy(result, deps)
	return result
}

// stepRoute is a router that lists a step, with the condition under which
// it picks the step.
type stepRoute struct {
	router    string
	condition *ir.Condition
}

// routes returns the routers that list node, which it depends on.
func (p *Plan) routes(node *Node) []stepRoute {
	var routes []stepRoute
	for _, depID := range p.Dependencies(node.id) {
		dep := p.GetNode(depID)
		if condition := dep.Step().Router.RouteCondition(node.Name()); condition != nil {
			routes = append(routes, stepRoute{router: dep.Name(), condition: condition})
		}
	}
	return routes
}

// runGraph returns the graph that decides which steps can start. It is built on
// first use, once planning has added every edge, from the restored statuses.
func (p *Plan) runGraph(ctx context.Context) *runGraph {
	if p.graph != nil {
		return p.graph
	}
	steps := make(map[int]graphStep, len(p.nodes))
	state := make(map[int]stepState, len(p.nodes))
	var held []int
	for _, node := range p.nodes {
		steps[node.id] = graphStep{
			name:              node.Name(),
			deps:              p.DependencyMap[node.id],
			dependents:        p.DependantMap[node.id],
			router:            node.Step().Router,
			continueOnSkipped: node.ContinueOn().Skipped,
		}
		s := node.State()
		if s.Hold != nil {
			held = append(held, node.id)
		}
		// A step on hold has not started.
		if s.Status != ir.NodeNotStarted && s.Status != ir.NodeOnHold {
			kept := s.StartedAt.IsZero() && (s.Status == ir.NodeAborted || s.Status == ir.NodeSkipped)
			state[node.id] = stepState{started: !kept, kept: kept, outcome: nodeOutcome(ctx, node), notRoutedBy: s.NotRoutedBy}
		}
	}
	p.graph = newRunGraph(steps, state)
	for _, id := range held {
		p.graph.hold(id, true)
	}
	return p.graph
}

// hold puts a step that has not started on hold, or releases it when hold is nil.
func (p *Plan) hold(ctx context.Context, node *Node, hold *ir.StepHold) {
	graph := p.runGraph(ctx)
	graph.hold(node.id, hold != nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	node.setHold(hold)
	node.showBlocked(graph.state[node.id])
}

// showBlocked shows the given steps that the graph blocks as aborted or skipped,
// and those that it holds as on hold, all at once to a reader of the plan.
func (p *Plan) showBlocked(ids []int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		p.nodeByID[id].showBlocked(p.graph.state[id])
	}
}

// Dependents returns the IDs of the nodes that depend on the given node.
func (p *Plan) Dependents(nodeID int) []int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	deps := p.DependantMap[nodeID]
	result := make([]int, len(deps))
	copy(result, deps)
	return result
}

// --- Status & Time ---

func (p *Plan) StartAt() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.startedAt
}

func (p *Plan) FinishAt() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.finishedAt
}

func (p *Plan) Duration() time.Duration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.finishedAt.IsZero() {
		return time.Since(p.startedAt)
	}
	return p.finishedAt.Sub(p.startedAt)
}

func (p *Plan) IsStarted() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return !p.startedAt.IsZero()
}

func (p *Plan) IsFinished() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return !p.finishedAt.IsZero()
}

func (p *Plan) Finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finishedAt = time.Now()
}

func (p *Plan) requestCancel() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancelRequested = true
}

func (p *Plan) isCancelRequested() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cancelRequested
}

// PlanNodeStates holds the state flags for nodes in a plan.
type PlanNodeStates struct {
	HasRunning    bool
	HasRetrying   bool
	HasWaiting    bool // a step waits for a person or is on hold
	HasNotStarted bool
	HasRejected   bool
	HasFailed     bool
	HasAborted    bool
}

// succeeded reports whether every node succeeded or was skipped.
func (s PlanNodeStates) succeeded() bool {
	return s == PlanNodeStates{}
}

// NodeStates returns which states the nodes are in.
// Single pass, single lock for atomic read.
func (p *Plan) NodeStates() PlanNodeStates {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var states PlanNodeStates
	for _, node := range p.nodes {
		switch node.State().Status {
		case ir.NodeRunning:
			states.HasRunning = true
		case ir.NodeRetrying:
			states.HasRetrying = true
		case ir.NodeWaiting, ir.NodeOnHold:
			states.HasWaiting = true
		case ir.NodeNotStarted:
			states.HasNotStarted = true
		case ir.NodeRejected:
			states.HasRejected = true
		case ir.NodeFailed:
			states.HasFailed = true
		case ir.NodeAborted:
			states.HasAborted = true
		case ir.NodeSucceeded, ir.NodeSkipped, ir.NodePartiallySucceeded:
			// Terminal states
		}
	}
	return states
}

// StepNames returns the names of the steps with one of the given statuses.
func (p *Plan) StepNames(statuses ...ir.NodeStatus) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var names []string
	for _, node := range p.nodes {
		if slices.Contains(statuses, node.State().Status) {
			names = append(names, node.Name())
		}
	}
	return names
}

// IsRunning checks if any node is currently running or pending.
func (p *Plan) IsRunning() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.isRunningLocked()
}

// HasActiveNodes checks if any node is actively executing or waiting for a retry.
func (p *Plan) HasActiveNodes() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hasActiveNodesLocked()
}

// isRunningLocked is the lock-free implementation for internal use.
func (p *Plan) isRunningLocked() bool {
	for _, node := range p.nodes {
		s := node.State().Status
		if s == ir.NodeRunning || s == ir.NodeRetrying {
			return true
		}
		if s == ir.NodeNotStarted && p.finishedAt.IsZero() {
			return true
		}
	}
	return false
}

func (p *Plan) hasActiveNodesLocked() bool {
	for _, node := range p.nodes {
		s := node.State().Status
		if s == ir.NodeRunning || s == ir.NodeRetrying || node.isExecuting() {
			return true
		}
	}
	return false
}

// CheckFinished checks if all nodes have completed (successfully or otherwise).
func (p *Plan) CheckFinished() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, node := range p.nodes {
		if node.State().Status == ir.NodeRunning ||
			node.State().Status == ir.NodeRetrying ||
			node.State().Status == ir.NodeNotStarted {
			return false
		}
	}
	return true
}

// NodeData returns a snapshot of data for all nodes.
func (p *Plan) NodeData() []NodeData {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var ret []NodeData
	for i, node := range p.nodes {
		ret = append(ret, node.NodeData())
		if node.retryOf != ir.NodeNotStarted {
			// Queueing and reserving a slot are in-memory scheduling
			// decisions. Crash repair must see the last execution.
			ret[i].State.Status = node.retryOf
			ret[i].State.RetryQueued = true
		}
	}
	return ret
}

// Helper
func stepsByName(dag *ir.DAG) map[string]ir.Step {
	m := make(map[string]ir.Step, len(dag.Steps))
	for _, s := range dag.Steps {
		m[s.Name] = s
	}
	return m
}
