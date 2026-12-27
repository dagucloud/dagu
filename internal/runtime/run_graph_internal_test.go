// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"fmt"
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
	// held is the set of steps on hold.
	held int
}

func (v graphVariant) steps() map[int]graphStep {
	steps := make(map[int]graphStep, graphSteps)
	bit := 0
	for id := range graphSteps {
		step := graphStep{name: fmt.Sprint(id), continueOnSkipped: v.tolerant>>id&1 == 1}
		if id < v.routers {
			step.router = &ir.RouterConfig{}
		}
		for dep := range id {
			if v.edges>>bit&1 == 1 {
				before := steps[dep]
				before.dependents = append(before.dependents, id)
				if before.router != nil {
					before.router.Routes = append(before.router.Routes, ir.RouteEntry{Targets: []string{step.name}})
				}
				steps[dep] = before
				step.deps = append(step.deps, dep)
			}
			bit++
		}
		if v.reversed {
			slices.Reverse(step.deps)
		}
		steps[id] = step
	}
	return steps
}

// repeats reports whether another variant makes the same graph: a step without
// edges comes before one that has some, or an option is set where it changes
// nothing.
func (v graphVariant) repeats() bool {
	steps := v.steps()
	joins, alone := false, false
	for id := range graphSteps {
		step := steps[id]
		joins = joins || len(step.deps) > 1
		edgeless := len(step.deps)+len(step.dependents) == 0
		if alone && !edgeless {
			return true
		}
		alone = alone || edgeless
		if step.continueOnSkipped && len(step.deps) == 0 {
			return true
		}
	}
	return v.reversed && !joins || v.routers > 0 && len(steps[v.routers-1].dependents) == 0
}

// copyGraph returns a graph in the state of g that can change on its own.
func copyGraph(g *runGraph) *runGraph {
	c := *g
	c.state = maps.Clone(g.state)
	c.held = maps.Clone(g.held)
	return &c
}

// stepKey and runKey are the state of a step and of a run as comparable values.
type stepKey struct {
	started, ready     bool
	held               bool
	outcome, blockedBy stepOutcome
	notRoutedBy        string
}

type runKey [graphSteps]stepKey

func keyOf(s stepState) stepKey {
	return stepKey{s.started, s.ready, s.held, s.outcome, s.blockedBy, strings.Join(s.notRoutedBy, ",")}
}

// startReady starts every step that can start and returns the state of the run.
func startReady(g *runGraph) (key runKey) {
	for id := range graphSteps {
		if g.state[id].ready {
			g.start(id)
		}
		key[id] = keyOf(g.state[id])
	}
	return key
}

// blockedEnd is how a step ends for the steps after it when the given end of a
// step before it blocks it.
var blockedEnd = map[stepOutcome]stepOutcome{
	outcomeFailed:    outcomeAborted,
	outcomeAborted:   outcomeAborted,
	outcomeRejected:  outcomeAborted,
	outcomeSkipped:   outcomeSkipped,
	outcomeNotRouted: outcomeNotRouted,
}

// routersOf states the routing rule of Spec 040 apart from the graph: the
// routers that do not route a step whose dependencies have all ended.
func routersOf(g *runGraph, step graphStep) []string {
	var deps []ir.RouteDependency
	for _, dep := range step.deps {
		deps = append(deps, ir.RouteDependency{
			Step:        g.steps[dep].name,
			NotRoutedBy: g.state[dep].notRoutedBy,
			Proceeds:    g.state[dep].outcome == outcomePassed,
			RoutesStep:  g.steps[dep].router.HasTarget(step.name),
		})
	}
	return ir.NotRoutedBy(deps, func(name string) (names []string) {
		for _, dep := range g.steps[int(name[0]-'0')].deps {
			names = append(names, g.steps[dep].name)
		}
		return names
	})
}

// wantState is the rule for a step that has not started. The first step before
// it that has not ended, or whose end blocks it, decides. When there is none,
// routing does, and then a hold.
func wantState(g *runGraph, id int) stepState {
	step := g.steps[id]
	want := stepState{}
	blocker := slices.IndexFunc(step.deps, func(dep int) bool {
		outcome := g.state[dep].outcome
		return outcome != outcomePassed && outcome != outcomeNotRouted
	})
	if blocker >= 0 {
		want.blockedBy = g.state[step.deps[blocker]].outcome
	} else if want.notRoutedBy = routersOf(g, step); len(want.notRoutedBy) > 0 {
		want.blockedBy = outcomeNotRouted
	} else {
		want.held = g.held[id]
		want.ready = !want.held
	}
	want.outcome = blockedEnd[want.blockedBy]
	if step.continueOnSkipped && (want.blockedBy == outcomeSkipped || want.blockedBy == outcomeNotRouted) {
		want.outcome = outcomePassed
	}
	return want
}

// graphRun checks every state that a run of one graph can reach.
type graphRun struct {
	*testing.T
	variant graphVariant
	// after holds the steps after each step.
	after [graphSteps][]int
	// reached holds the states that the run reaches without a retry.
	reached map[runKey]*runGraph
}

func (r *graphRun) check(ok bool, g *runGraph, law string, args ...any) {
	if !ok {
		r.Helper()
		r.Fatalf("%+v in state %+v: %s", r.variant, g.state, fmt.Sprintf(law, args...))
	}
}

// eachEnd ends each running step but waiting in every way, and calls next with
// the graph after each.
func (r *graphRun) eachEnd(g *runGraph, waiting int, next func(*runGraph)) {
	for id := range graphSteps {
		if state := g.state[id]; id == waiting || !state.started || state.outcome != outcomeNone {
			continue
		}
		ends := []stepOutcome{outcomePassed, outcomeFailed, outcomeAborted, outcomeRejected}
		if !g.steps[id].continueOnSkipped {
			ends = append(ends, outcomeSkipped)
		}
		var router []string
		if deps := g.steps[id].deps; len(deps) > 0 && slices.Min(deps) < r.variant.routers {
			ends = append(ends, outcomeNotRouted)
			router = []string{g.steps[slices.Min(deps)].name}
		}
		for _, end := range ends {
			ended := copyGraph(g)
			var routers []string
			if end == outcomeNotRouted {
				routers = router
			}
			decided := ended.finish(id, end, routers)
			for other := range graphSteps {
				state := ended.state[other]
				r.check(slices.Contains(decided, other) == (state.decided() && !g.state[other].decided()),
					ended, "finish of %d must return %d only if it decided it", id, other)
				// The steps after a waiting retry still show its earlier end.
				if !state.started && (waiting < 0 || !slices.Contains(r.after[waiting], other)) {
					r.check(keyOf(wantState(ended, other)) == keyOf(state), ended, "step %d breaks the rule", other)
				}
			}
			next(ended)
		}
	}
}

// retry checks a retry of the failed step id from g, whatever else ends before
// it starts.
func (r *graphRun) retry(g *runGraph, id int) {
	waiting := copyGraph(g)
	waiting.requeue(id)
	for other := range graphSteps {
		r.check(other == id || keyOf(waiting.state[other]) == keyOf(g.state[other]),
			g, "an accepted retry of %d changed %d before it started", id, other)
	}
	seen := make(map[runKey]bool)
	for work := []*runGraph{waiting}; len(work) > 0; {
		waiting, work = work[len(work)-1], work[:len(work)-1]

		started := copyGraph(waiting)
		started.start(id)
		r.check(r.reached[startReady(started)] != nil, started, "the retry of %d left a trace of its failure", id)

		refused := copyGraph(waiting)
		refused.finish(id, outcomeFailed, nil)
		r.check(r.reached[startReady(refused)] != nil, refused, "the retry of %d did not start but changed the run", id)

		r.eachEnd(waiting, id, func(ended *runGraph) {
			if key := startReady(ended); !seen[key] {
				seen[key] = true
				work = append(work, ended)
			}
		})
	}
}

// hold checks that putting the step id on hold, or releasing it, in any state of
// the run changes no other step, and leaves the run as if it had been so from the
// start, which is a state that the run want reaches.
func (r *graphRun) hold(id int, held bool, want *graphRun) {
	for _, g := range r.reached {
		if g.state[id].started {
			continue
		}
		changed := copyGraph(g)
		changed.hold(id, held)
		for other := range graphSteps {
			r.check(other == id || keyOf(changed.state[other]) == keyOf(g.state[other]), g, "hold=%t of %d changed %d", held, id, other)
		}
		r.check(want.reached[startReady(changed)] != nil, changed, "hold=%t of %d left a trace of the time before", held, id)
	}
}

// rewind checks that a push back to the ended step id leaves g as if that step and
// the ones after it had never started.
func (r *graphRun) rewind(g *runGraph, id int) {
	after := append([]int{id}, r.after[id]...)
	if slices.ContainsFunc(after, func(next int) bool { return g.state[next].started && !g.state[next].ended() }) {
		return
	}
	rewound := copyGraph(g)
	rewound.rewind(after)
	r.check(rewound.state[id].ready && r.reached[startReady(rewound)] != nil, rewound, "the rewind to %d left a trace", id)
}

// The laws of the graph hold in every state that a run of a small graph can
// reach, with every way for each step to end, in every order:
//
//   - A step that has not started is what wantState says. With the steps that
//     started, this leaves one possible state for each step.
//   - A failed step can run again until a step after it starts.
//   - A failed step that runs again leaves the run as if it had never failed, and
//     one that cannot start again leaves it as if nobody had asked.
//   - A step that is rewound, with the steps after it, can start, and leaves the
//     run as if none of them had started.
//   - A step on hold does not start, and neither do the steps after it. Once
//     released, it leaves the run as if nobody had held it.
//
// The graph sees a failure that continue_on covers as a success, and a step that
// repeats as one that has not ended.
func TestRunGraphLaws(t *testing.T) {
	t.Parallel()

	explore := func(v graphVariant) *graphRun {
		start := newRunGraph(v.steps(), map[int]stepState{})
		for id := range graphSteps {
			start.hold(id, v.held>>id&1 == 1)
		}
		r := &graphRun{T: t, variant: v, reached: map[runKey]*runGraph{startReady(start): start}}
		for id := graphSteps - 1; id >= 0; id-- {
			for _, next := range start.steps[id].dependents {
				r.after[id] = append(append(r.after[id], next), r.after[next]...)
			}
		}
		for work := []*runGraph{start}; len(work) > 0; {
			g := work[len(work)-1]
			work = work[:len(work)-1]
			r.eachEnd(g, -1, func(ended *runGraph) {
				if key := startReady(ended); r.reached[key] == nil {
					r.reached[key] = ended
					work = append(work, ended)
				}
			})
		}
		for _, g := range r.reached {
			for id := range graphSteps {
				if g.state[id].started {
					r.rewind(g, id)
				}
				if state := g.state[id]; !state.started || state.outcome != outcomeFailed {
					continue
				}
				used := slices.ContainsFunc(r.after[id], func(next int) bool { return g.state[next].started })
				r.check((g.usedBy(id) != "") == used, g, "step %d was used: want %t", id, used)
				if !used {
					r.retry(g, id)
				}
			}
		}
		return r
	}
	for edges := range 1 << (graphSteps * (graphSteps - 1) / 2) {
		for _, reversed := range []bool{false, true} {
			// The first step is never blocked, and nothing depends on the last one.
			for _, tolerant := range []int{0b0000, 0b0010, 0b0100, 0b0110} {
				for routers := range 3 {
					v := graphVariant{edges: edges, reversed: reversed, tolerant: tolerant, routers: routers}
					if v.repeats() {
						continue
					}
					released := explore(v)
					// The order of the dependencies and a hold do not meet.
					for id := 1; id < graphSteps && !reversed; id++ {
						v.held = 1 << id
						held := explore(v)
						held.hold(id, false, released)
						released.hold(id, true, held)
					}
				}
			}
		}
	}
}

// A limit on active steps makes visible in which order finish returns steps:
// the ones that it reaches first come first, also along two skipped branches.
func TestRunGraphOrder(t *testing.T) {
	t.Parallel()

	g := newRunGraph(map[int]graphStep{
		0: {dependents: []int{1, 2}},
		1: {deps: []int{0}, dependents: []int{3}, continueOnSkipped: true},
		2: {deps: []int{0}, dependents: []int{4}, continueOnSkipped: true},
		3: {deps: []int{1}},
		4: {deps: []int{2}},
	}, map[int]stepState{})
	g.start(0)
	require.Equal(t, []int{1, 2, 3, 4}, g.finish(0, outcomeSkipped, nil))
}

// A step that an earlier attempt left blocked waits again once the failed step
// before it runs again.
func TestRunGraphKept(t *testing.T) {
	t.Parallel()

	g := newRunGraph(map[int]graphStep{
		0: {dependents: []int{1}},
		1: {deps: []int{0}},
	}, map[int]stepState{
		0: {started: true, outcome: outcomeFailed},
		1: {kept: true, outcome: outcomeAborted},
	})
	require.Empty(t, g.usedBy(0))
	g.requeue(0)
	g.start(0)
	require.Equal(t, []int{1}, g.finish(0, outcomePassed, nil))
	require.True(t, g.state[1].ready)
}

// A step that never starts shows which end before it is the reason.
func TestShowBlocked(t *testing.T) {
	t.Parallel()

	for blockedBy, want := range map[stepOutcome]NodeState{
		outcomeNone:     {},
		outcomeFailed:   {Status: ir.NodeAborted, Error: ErrUpstreamFailed},
		outcomeAborted:  {Status: ir.NodeAborted, Error: ErrUpstreamAborted},
		outcomeRejected: {Status: ir.NodeAborted, Error: ErrUpstreamRejected},
		outcomeSkipped:  {Status: ir.NodeSkipped, Error: ErrUpstreamSkipped},
	} {
		node := &Node{}
		node.showBlocked(stepState{blockedBy: blockedBy})
		require.Equal(t, want, node.State())
	}
}
