// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "slices"

// HasTarget reports whether a route of the router lists target.
func (r *RouterConfig) HasTarget(target string) bool {
	return r != nil && slices.ContainsFunc(r.Routes, func(route RouteEntry) bool {
		return slices.Contains(route.Targets, target)
	})
}

// RouteCondition returns the condition under which the router picks target:
// the router's value matches a pattern of a route that lists target. It
// returns nil when no route lists target.
func (r *RouterConfig) RouteCondition(target string) *Condition {
	if r == nil {
		return nil
	}
	var patterns []string
	for _, route := range r.Routes {
		if slices.Contains(route.Targets, target) && !slices.Contains(patterns, route.Pattern) {
			patterns = append(patterns, route.Pattern)
		}
	}
	switch len(patterns) {
	case 0:
		return nil
	case 1:
		return &Condition{Condition: r.Value, Expected: patterns[0]}
	default:
		return &Condition{Condition: r.Value, ExpectedAny: patterns}
	}
}

// RouteDependency is a finished dependency of a step, as routing reads it.
type RouteDependency struct {
	// Step names the dependency.
	Step string
	// NotRoutedBy names the routers that did not route the dependency.
	NotRoutedBy []string
	// Proceeds reports that the steps after the dependency run as though it
	// succeeded, as success, continue_on, or a retry makes them.
	Proceeds bool
	// RoutesStep reports that the dependency is a router whose routes list
	// the step.
	RoutesStep bool
}

// NotRoutedBy returns the routers that do not route a step (Spec 040), given
// its finished dependencies, or nil when the step is routed.
//
// A dependency that is not routed leaves the step not routed by the same
// routers, unless the step joins a picked route: another of its routed
// dependencies is, or runs after, one of those routers. A router that is not
// routed picks no route, so a step it lists joins none. depends returns the
// names of the steps a step depends on.
func NotRoutedBy(deps []RouteDependency, depends func(step string) []string) []string {
	var routers []string
	for _, dep := range deps {
		if dep.routed() {
			continue
		}
		if dep.RoutesStep || !joinsPickedRoute(dep, deps, depends) {
			for _, router := range dep.NotRoutedBy {
				if !slices.Contains(routers, router) {
					routers = append(routers, router)
				}
			}
		}
	}
	return routers
}

func (d RouteDependency) routed() bool {
	return d.Proceeds || len(d.NotRoutedBy) == 0
}

// joinsPickedRoute reports whether another routed dependency is, or runs
// after, a router that did not route dep.
func joinsPickedRoute(dep RouteDependency, deps []RouteDependency, depends func(step string) []string) bool {
	for _, router := range dep.NotRoutedBy {
		for _, other := range deps {
			if other.routed() && (other.Step == router || follows(depends, other.Step, router)) {
				return true
			}
		}
	}
	return false
}

// follows reports whether step depends, directly or transitively, on router.
func follows(depends func(step string) []string, step, router string) bool {
	seen := map[string]struct{}{step: {}}
	queue := []string{step}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, dep := range depends(current) {
			if dep == router {
				return true
			}
			if _, ok := seen[dep]; !ok {
				seen[dep] = struct{}{}
				queue = append(queue, dep)
			}
		}
	}
	return false
}
