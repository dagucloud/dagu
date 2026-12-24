// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// graphSteps is the number of steps of each graph. A step without edges makes a
// smaller graph of the others.
const graphSteps = 4

// storedRun is a reference for runGraph that applies the same rules in place. It
// writes a decision into the status of the step, as if the step had ended, so
// a retry has to find it and take it back.
type storedRun struct {
	status  [graphSteps]ir.NodeStatus
	err     [graphSteps]error
	routers [graphSteps]string // that did not route the step, one byte each
	retry   int                // step whose retry waits to start, or -1
}

func (s *storedRun) set(id int, status ir.NodeStatus, err error, routers string) {
	s.status[id], s.err[id], s.routers[id] = status, err, routers
}

func (s *storedRun) isReady(steps map[int]graphStep, id int) bool {
	routing := false
	for _, dep := range steps[id].deps {
		switch s.status[dep] {
		case ir.NodeSucceeded, ir.NodePartiallySucceeded:
		case ir.NodeFailed:
			s.set(id, ir.NodeAborted, ErrUpstreamFailed, "")
			return false
		case ir.NodeSkipped:
			switch {
			case steps[dep].continueOnSkipped:
			case s.routers[dep] != "":
				routing = true
			default:
				s.set(id, ir.NodeSkipped, ErrUpstreamSkipped, "")
				return false
			}
		case ir.NodeAborted:
			s.set(id, ir.NodeAborted, ErrUpstreamAborted, "")
			return false
		case ir.NodeRejected:
			s.set(id, ir.NodeAborted, ErrUpstreamRejected, "")
			return false
		case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting:
			return false
		}
	}
	if !routing {
		return true
	}
	var deps []ir.RouteDependency
	for _, dep := range steps[id].deps {
		deps = append(deps, ir.RouteDependency{
			Step:        steps[dep].name,
			NotRoutedBy: strings.Split(s.routers[dep], ""),
			Proceeds:    s.status[dep] == ir.NodeSucceeded || steps[dep].continueOnSkipped,
			RoutesStep:  steps[dep].router.HasTarget(steps[id].name),
		})
	}
	routers := ir.NotRoutedBy(deps, func(name string) (names []string) {
		for _, dep := range steps[int(name[0]-'0')].deps {
			names = append(names, steps[dep].name)
		}
		return names
	})
	if len(routers) > 0 {
		s.set(id, ir.NodeSkipped, nil, strings.Join(routers, ""))
		return false
	}
	return true
}

// complete decides the steps after id and returns the ones to start, in order.
func (s *storedRun) complete(steps map[int]graphStep, id int) (ready []int) {
	for queue := []int{id}; len(queue) > 0; queue = queue[1:] {
		for _, next := range steps[queue[0]].dependents {
			if s.status[next] != ir.NodeNotStarted || slices.Contains(ready, next) {
				continue
			}
			if s.isReady(steps, next) {
				ready = append(ready, next)
			} else if s.status[next] != ir.NodeNotStarted {
				queue = append(queue, next)
			}
		}
	}
	return ready
}

// dependents returns the steps after id, and whether id can run again.
func (s *storedRun) dependents(steps map[int]graphStep, id int) (after []int, safe bool) {
	safe = true
	after = []int{id}
	for i := 0; i < len(after); i++ {
		for _, next := range steps[after[i]].dependents {
			if slices.Contains(after, next) {
				continue
			}
			after = append(after, next)
			blocked := s.err[next] == ErrUpstreamFailed || s.err[next] == ErrUpstreamAborted
			safe = safe && (blocked || s.status[next] == ir.NodeNotStarted)
		}
	}
	return after[1:], safe
}

// startRetry takes back the decisions that followed from the failure of id.
func (s *storedRun) startRetry(steps map[int]graphStep, id int) {
	after, _ := s.dependents(steps, id)
	for _, next := range after {
		if s.err[next] == ErrUpstreamFailed || s.err[next] == ErrUpstreamAborted {
			s.set(next, ir.NodeNotStarted, nil, "")
		}
	}
	s.set(id, ir.NodeRunning, nil, "")
	for changed := true; changed; {
		changed = false
		for _, next := range after {
			if s.status[next] == ir.NodeNotStarted {
				s.isReady(steps, next)
				changed = changed || s.status[next] != ir.NodeNotStarted
			}
		}
	}
}

// graphVariant is one way to define the steps of a graph.
type graphVariant struct {
	// edges is the set of pairs of steps where the later depends on the earlier.
	edges int
	// reversed lists the dependencies of a step from the last to the first.
	reversed bool
	// tolerant is the set of steps with continue_on.skipped.
	tolerant int
	// routers is the number of steps, from the first, that route each step
	// that depends on them.
	routers int
	// allEnds also ends steps as aborted and rejected.
	allEnds bool
}

func (v graphVariant) steps() map[int]graphStep {
	steps := make(map[int]graphStep, graphSteps)
	for id := range graphSteps {
		steps[id] = graphStep{name: string(rune('0' + id)), continueOnSkipped: v.tolerant>>id&1 == 1}
	}
	bit := 0
	for id := range graphSteps {
		for dep := range id {
			if v.edges>>bit&1 == 1 {
				step, before := steps[id], steps[dep]
				step.deps = append(step.deps, dep)
				before.dependents = append(before.dependents, id)
				steps[id], steps[dep] = step, before
			}
			bit++
		}
	}
	for id, step := range steps {
		if v.reversed {
			slices.Reverse(step.deps)
		}
		if id < v.routers {
			var targets []string
			for _, next := range step.dependents {
				targets = append(targets, steps[next].name)
			}
			step.router = &ir.RouterConfig{Routes: []ir.RouteEntry{{Targets: targets}}}
		}
		steps[id] = step
	}
	return steps
}

// distinct reports whether each part of the variant changes the graph.
func (v graphVariant) distinct() bool {
	joins, routes := false, v.routers == 0
	for id, step := range v.steps() {
		joins = joins || len(step.deps) > 1
		routes = routes || (id == v.routers-1 && len(step.dependents) > 0)
	}
	return routes && (joins || !v.reversed)
}

// explore visits every state that a run of the graph can reach, with every way
// for each step to end, in every order, and with a retry of every failure.
func (v graphVariant) explore(t *testing.T, shown map[stepOutcome]NodeState) (states int) {
	type run struct {
		graph  *runGraph
		stored storedRun
	}
	steps := v.steps()
	seen := make(map[storedRun]bool)
	var work []run
	// visit runs next on a copy of from. It returns the steps to start, as
	// both decide them.
	visit := func(from run, next func(*run) (graph, stored []int)) {
		to := run{graph: &runGraph{steps: from.graph.steps, order: from.graph.order, ids: from.graph.ids, state: maps.Clone(from.graph.state)}, stored: from.stored}
		ready, want := next(&to)
		if !slices.Equal(want, ready) {
			require.Equal(t, want, ready, "%+v starts other steps after %+v", v, from.stored)
		}
		for _, id := range ready {
			to.graph.start(id)
			to.stored.status[id] = ir.NodeRunning
		}
		if !seen[to.stored] {
			seen[to.stored] = true
			work = append(work, to)
		}
	}
	readyOf := func(g *runGraph, ids []int) (ready []int) {
		for _, id := range ids {
			if g.state[id].ready {
				ready = append(ready, id)
			}
		}
		return ready
	}

	visit(run{graph: newRunGraph(steps, map[int]stepState{}), stored: storedRun{retry: -1}}, func(r *run) (graph, stored []int) {
		for id := range graphSteps {
			if r.stored.isReady(steps, id) {
				stored = append(stored, id)
			}
			if r.graph.state[id].ready {
				graph = append(graph, id)
			}
		}
		return graph, stored
	})
	for ; len(work) > 0; states++ {
		at := work[len(work)-1]
		work = work[:len(work)-1]

		started := make(map[int]stepState, graphSteps)
		for id := range graphSteps {
			state := at.graph.state[id]
			if state.started {
				started[id] = state
				continue
			}
			same := shown[state.blockedBy].Status == at.stored.status[id] && strings.Join(state.notRoutedBy, "") == at.stored.routers[id] &&
				(state.blockedBy == outcomeNotRouted || shown[state.blockedBy].Error == at.stored.err[id])
			require.True(t, same, "%+v: step %d is %+v, want %+v", v, id, state, at.stored)
		}
		if at.stored.retry < 0 {
			// Nothing is left of a failure that was retried: the state follows
			// from the steps that started.
			fresh := newRunGraph(steps, started)
			require.True(t, maps.EqualFunc(fresh.state, at.graph.state, func(a, b stepState) bool {
				return a.started == b.started && a.outcome == b.outcome && a.ready == b.ready &&
					a.blockedBy == b.blockedBy && slices.Equal(a.notRoutedBy, b.notRoutedBy)
			}), "%+v: %+v, want %+v", v, at.graph.state, fresh.state)
		}

		for id := range graphSteps {
			finish := func(status ir.NodeStatus, outcome stepOutcome, routers string) {
				visit(at, func(r *run) ([]int, []int) {
					r.stored.set(id, status, nil, routers)
					if outcome != outcomePassed && status == ir.NodeSkipped && steps[id].continueOnSkipped {
						outcome = outcomePassed
					}
					return readyOf(r.graph, r.graph.finish(id, outcome, strings.Split(routers, ""))), r.stored.complete(steps, id)
				})
			}
			switch {
			case at.stored.retry == id:
				visit(at, func(r *run) (_, _ []int) {
					r.stored.retry = -1
					r.stored.startRetry(steps, id)
					r.graph.start(id)
					return nil, nil
				})
				// The retry cannot start, so its failure stands.
				at.stored.retry = -1
				finish(ir.NodeFailed, outcomeFailed, "")
				at.stored.retry = id
			case at.stored.status[id] == ir.NodeRunning:
				finish(ir.NodeSucceeded, outcomePassed, "")
				finish(ir.NodeFailed, outcomeFailed, "")
				finish(ir.NodeSkipped, outcomeSkipped, "")
				if v.allEnds {
					finish(ir.NodeAborted, outcomeAborted, "")
					finish(ir.NodeRejected, outcomeRejected, "")
				}
				if slices.ContainsFunc(steps[id].deps, func(dep int) bool { return dep < v.routers }) {
					finish(ir.NodeSkipped, outcomeNotRouted, steps[slices.Min(steps[id].deps)].name)
				}
			case at.stored.status[id] == ir.NodeFailed:
				_, safe := at.stored.dependents(steps, id)
				require.Equal(t, safe, at.graph.canRunAgain(id), "%+v: step %d can run again in %+v", v, id, at.stored)
				if safe && at.stored.retry < 0 {
					visit(at, func(r *run) (_, _ []int) {
						r.stored.retry = id
						r.stored.set(id, ir.NodeNotStarted, nil, "")
						r.graph.requeue(id)
						return nil, nil
					})
				}
			}
		}
	}
	return states
}

// The graph must decide every step like the reference, in every state that a
// small run can reach. It sees a failure that continue_on covers as a success,
// and a step that repeats as one that has not ended.
func TestRunGraphMatchesStoredRules(t *testing.T) {
	t.Parallel()

	shown := make(map[stepOutcome]NodeState)
	for blockedBy := outcomeNone; blockedBy <= outcomeNotRouted; blockedBy++ {
		node := &Node{}
		node.showBlocked(stepState{blockedBy: blockedBy})
		shown[blockedBy] = node.State()
	}
	states := 0
	for edges := range 1 << (graphSteps * (graphSteps - 1) / 2) {
		// The first step is never blocked, and nothing depends on the last one.
		for _, tolerant := range []int{0b0000, 0b0010, 0b0100, 0b0110} {
			for routers := range 3 {
				for _, reversed := range []bool{false, true} {
					v := graphVariant{edges: edges, reversed: reversed, tolerant: tolerant, routers: routers, allEnds: routers == 0 && tolerant == 0}
					if v.distinct() {
						states += v.explore(t, shown)
					}
				}
			}
		}
	}
	t.Logf("compared %d states", states)
}
