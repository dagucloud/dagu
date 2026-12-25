// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"slices"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// This file decides what follows from the steps of a run: which steps can
// start, which never will, and the status of the run. It has no I/O, clock, or
// lock. The runner tells it what happened and shows what it decides in the
// status of each step.

// stepOutcome is what the end of a step means to the steps after it.
type stepOutcome int

const (
	// outcomeNone is the outcome of a step that has not ended, which includes
	// one that waits for a retry.
	outcomeNone stepOutcome = iota
	// outcomeWaiting is that of a step that ran and now waits for a person.
	outcomeWaiting
	// outcomePassed lets the steps after it run. The step succeeded, or the run
	// continues past it because of continue_on, a retry, or the node list.
	outcomePassed
	outcomeFailed
	outcomeAborted
	outcomeRejected
	outcomeSkipped
	// outcomeNotRouted is a skip that leaves the steps after it to routing
	// (Spec 040).
	outcomeNotRouted
)

// runGraph holds the steps of a run and decides the steps that have not
// started from the ones that have.
type runGraph struct {
	steps map[int]graphStep // by node ID
	state map[int]stepState // by node ID
	held  map[int]bool      // by node ID; a person keeps the step from starting
	order []int             // every step, after the steps it depends on
	ids   map[string]int    // node ID by step name
}

// graphStep is a step as the DAG defines it.
type graphStep struct {
	name string
	// deps are the steps it depends on. The first one that is unfinished or
	// blocks the step decides, so their order matters.
	deps              []int
	dependents        []int
	router            *ir.RouterConfig
	continueOnSkipped bool
}

// stepState is what is known about a step. The runner records it for a step
// that started. For any other step it only caches what decide returned, so a
// step that starts again has nothing to undo.
type stepState struct {
	started bool
	// kept reports a step that never ran, and that an earlier attempt or the
	// node list settled. An aborted one is decided again once a step before it
	// runs again.
	kept    bool
	outcome stepOutcome
	// notRoutedBy names the routers that did not route the step.
	notRoutedBy []string

	// ready reports that every dependency lets the step start, and held that
	// only a person who has to release the step does not.
	ready bool
	held  bool
	// blockedBy is the outcome of the dependency that keeps the step from ever
	// starting, or outcomeNone.
	blockedBy stepOutcome
}

// decided reports whether nothing before the step can change its state.
func (s stepState) decided() bool {
	return s.started || s.kept || s.ready || s.held || s.blockedBy != outcomeNone
}

// ended reports whether the step has ended, however it did.
func (s stepState) ended() bool {
	return s.outcome != outcomeNone && s.outcome != outcomeWaiting
}

// newRunGraph returns the graph of steps, where state holds the started and the
// kept ones.
func newRunGraph(steps map[int]graphStep, state map[int]stepState) *runGraph {
	g := &runGraph{steps: steps, state: state, held: make(map[int]bool), ids: make(map[string]int, len(steps))}
	seen := make(map[int]bool, len(steps))
	var visit func(id int)
	visit = func(id int) {
		if seen[id] {
			return
		}
		seen[id] = true
		for _, dep := range steps[id].deps {
			visit(dep)
		}
		g.order = append(g.order, id)
	}
	for id, step := range steps {
		g.ids[step.name] = id
		visit(id)
	}
	g.decideAll(g.order)
	return g
}

// hold keeps a step that has not started from starting, or releases it.
func (g *runGraph) hold(id int, held bool) {
	g.held[id] = held
	g.decideAll([]int{id})
}

// rewind makes steps that have ended, or wait, as if they had never started. The
// steps after them have to be among them.
func (g *runGraph) rewind(ids []int) {
	for _, id := range ids {
		g.state[id] = stepState{}
	}
	g.decideAll(g.order)
}

// requeue records that an ended step waits to run again. The steps that its end
// blocked stay blocked until it starts. If it cannot start, finish must record
// its earlier end again.
func (g *runGraph) requeue(id int) {
	g.state[id] = stepState{started: true}
}

// start records that a step runs, for the first time or again.
func (g *runGraph) start(id int) {
	again := g.state[id].started
	g.state[id] = stepState{started: true}
	if again {
		after := g.downstream(id)
		for _, next := range after {
			if state := g.state[next]; state.kept && state.outcome == outcomeAborted {
				g.state[next] = stepState{}
			}
		}
		g.decideAll(after)
	}
}

// finish records how a step ended. It returns the steps that this decides, in
// the order in which they were reached: those that can start now, those on hold,
// and those that never will.
func (g *runGraph) finish(id int, outcome stepOutcome, notRoutedBy []string) []int {
	g.state[id] = stepState{started: true, outcome: outcome, notRoutedBy: notRoutedBy}
	var decided []int
	for queue := []int{id}; len(queue) > 0; queue = queue[1:] {
		for _, next := range g.steps[queue[0]].dependents {
			if g.state[next].decided() {
				continue
			}
			state := g.decide(next)
			if !state.decided() {
				continue
			}
			g.state[next] = state
			decided = append(decided, next)
			if !state.ready {
				queue = append(queue, next)
			}
		}
	}
	return decided
}

// decideAll decides those of the steps that have not started. A step must come
// after the ones it depends on.
func (g *runGraph) decideAll(ids []int) {
	for _, id := range ids {
		if state := g.state[id]; !state.started && !state.kept {
			g.state[id] = g.decide(id)
		}
	}
}

// decide returns the state of a step that has not started, from the states of
// the steps it depends on. The step is aborted after a failure and skipped
// after a skip. A dependency that is not routed leaves the decision to routing,
// which needs every dependency finished.
func (g *runGraph) decide(id int) stepState {
	step := g.steps[id]
	routing := false
	for _, dep := range step.deps {
		switch outcome := g.state[dep].outcome; outcome {
		case outcomePassed:
		case outcomeNotRouted:
			routing = true
		case outcomeNone, outcomeWaiting:
			return stepState{}
		case outcomeSkipped:
			return step.skipped(outcome, nil)
		case outcomeFailed, outcomeAborted, outcomeRejected:
			return stepState{outcome: outcomeAborted, blockedBy: outcome}
		}
	}
	if routing {
		if routers := g.notRoutedBy(step); len(routers) > 0 {
			return step.skipped(outcomeNotRouted, routers)
		}
	}
	return stepState{ready: !g.held[id], held: g.held[id]}
}

// skipped returns the state of a step that is skipped because of blockedBy.
func (s graphStep) skipped(blockedBy stepOutcome, notRoutedBy []string) stepState {
	state := stepState{outcome: blockedBy, blockedBy: blockedBy, notRoutedBy: notRoutedBy}
	if s.continueOnSkipped {
		state.outcome = outcomePassed
	}
	return state
}

// notRoutedBy returns the routers that do not route a step whose dependencies
// have all finished.
func (g *runGraph) notRoutedBy(step graphStep) []string {
	deps := make([]ir.RouteDependency, 0, len(step.deps))
	for _, id := range step.deps {
		dep, state := g.steps[id], g.state[id]
		deps = append(deps, ir.RouteDependency{
			Step:        dep.name,
			NotRoutedBy: state.notRoutedBy,
			Proceeds:    state.outcome == outcomePassed,
			RoutesStep:  dep.router.HasTarget(step.name),
		})
	}
	return ir.NotRoutedBy(deps, func(name string) []string {
		ids := g.steps[g.ids[name]].deps
		names := make([]string, 0, len(ids))
		for _, id := range ids {
			names = append(names, g.steps[id].name)
		}
		return names
	})
}

// downstream returns every step after a step, each after the ones it depends on.
func (g *runGraph) downstream(id int) []int {
	reached := map[int]bool{id: true}
	var after []int
	for _, next := range g.order {
		if slices.ContainsFunc(g.steps[next].deps, func(dep int) bool { return reached[dep] }) {
			reached[next] = true
			after = append(after, next)
		}
	}
	return after
}

// usedBy returns the name of the first step after a step that used its result,
// as it started or is about to, or "" when none did. Such a step can run again.
func (g *runGraph) usedBy(id int) string {
	for _, next := range g.downstream(id) {
		if state := g.state[next]; state.started || state.ready {
			return g.steps[next].name
		}
	}
	return ""
}

// runFacts is what the status of a run depends on besides its steps.
type runFacts struct {
	// failed reports that the run failed before its steps, whatever they did.
	failed   bool
	canceled bool
	started  bool
	finished bool
	// errored reports that the run recorded an error, of a step or its own.
	errored  bool
	timedOut bool
	// agent reports that an agent decides whether the work is done.
	agent bool
	// forced replaces the status that the ended steps give the run.
	forced *ir.Status
}

// openStatus returns the status of a run that its steps do not decide by how
// they ended, or false when they do.
func openStatus(steps PlanNodeStates, run runFacts) (ir.Status, bool) {
	switch {
	case run.failed:
		return ir.Failed, true
	case run.canceled && !steps.succeeded():
		return ir.Aborted, true
	case !run.started:
		return ir.NotStarted, true
	case steps.HasRunning:
		return ir.Running, true
	case steps.HasRetrying:
		return ir.Queued, true
	case steps.HasRejected:
		return ir.Rejected, true
	case steps.HasWaiting:
		return ir.Waiting, true
	case steps.HasNotStarted && !run.finished:
		return ir.Running, true
	case run.forced != nil:
		return *run.forced, true
	}
	return ir.NotStarted, false
}

// endedStep is what the end of a step means to the status of the run.
type endedStep struct {
	status ir.NodeStatus
	// continues reports that continue_on lets the run continue past the
	// failure, and markedSuccess that it also counts the step as a success.
	continues     bool
	markedSuccess bool
	// blocked reports that this attempt set out to run the step, and a failed
	// or aborted step before it kept it from running.
	blocked bool
}

// endStatus returns the status of a run whose steps have all ended.
func endStatus(steps []endedStep, run runFacts) ir.Status {
	var succeeded, tolerated, failed, aborted, unfinished bool
	for _, step := range steps {
		// The work of a step that never ran is not done.
		unfinished = unfinished || step.blocked
		switch step.status {
		case ir.NodeSucceeded:
			succeeded = true
		case ir.NodePartiallySucceeded:
			succeeded, tolerated = true, true
		case ir.NodeFailed:
			failed = true
			unfinished = unfinished || !step.continues
			tolerated = tolerated || (step.continues && !step.markedSuccess)
		case ir.NodeAborted:
			aborted = true
		case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeSkipped, ir.NodeWaiting, ir.NodeOnHold, ir.NodeRejected:
			// A skipped step alone is no success, and the others do not end a run.
		}
	}
	partial := succeeded && tolerated && !unfinished
	switch {
	// A step that an earlier attempt left failed set no error in this one.
	case !partial && (run.errored || failed):
		return ir.Failed
	// The work of an aborted step is not done, also when an earlier attempt left
	// it so. In an agent DAG the agent decides whether the work is done.
	case aborted && !run.agent && run.timedOut:
		return ir.Failed
	case aborted && !run.agent:
		return ir.Aborted
	case partial:
		return ir.PartiallySucceeded
	}
	return ir.Succeeded
}
