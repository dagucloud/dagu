// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// labelCover heads a coverage line of the text report.
const labelCover = "COVER"

// stepCoverage is what one completed case did with one step or handler.
type stepCoverage struct {
	label string
	// handler is set for a lifecycle handler, whose label may equal a step's.
	handler bool
	// reached is set when the step or handler started.
	reached bool
	// asserted is set when the case reached the step or handler and its
	// expect has a step assertion for it: an assertion in a case that did
	// not reach it tests none of its behavior.
	asserted bool
}

// coverage returns the coverage of the steps in DAG order, then the
// handlers, from the case's run and the expect it was checked against.
func (c *testCase) coverage(expect dagtest.Expect, status *ir.DAGRunStatus) []stepCoverage {
	one := func(label string, s dagtest.StepExpect) stepCoverage {
		cov := stepCoverage{label: label, handler: s.Handler != ""}
		// Any attempt of the run, a retry included, may have started it.
		cov.reached = slices.ContainsFunc(append(slices.Clone(c.ended), status), func(st *ir.DAGRunStatus) bool {
			return nodeStarted(expectedNode(st, c.waited, s))
		})
		cov.asserted = cov.reached && slices.ContainsFunc(expect.Steps, func(e dagtest.StepExpect) bool {
			return e.Step == s.Step && e.Handler == s.Handler
		})
		return cov
	}
	var out []stepCoverage
	for _, step := range c.dag.Steps {
		out = append(out, one(stepLabel(step), dagtest.StepExpect{Step: step.Name}))
	}
	for _, h := range lifecycleHandlers(c.dag.HandlerOn) {
		out = append(out, one(h.Key, h))
	}
	return out
}

// nodeStarted reports whether a step or handler started. A skipped one did
// not, nor did one aborted before it started, as after a failed upstream
// step. A node that never started has an empty start time, or "-".
func nodeStarted(node *ir.Node) bool {
	if node == nil || node.Status == ir.NodeSkipped {
		return false
	}
	return node.StartedAt != "" && node.StartedAt != "-"
}

// dagCoverage is the coverage gaps of one tested DAG file.
type dagCoverage struct {
	// key identifies the DAG file with symbolic links resolved, and dag
	// names it in the report.
	key string
	dag string
	// keys lists the steps and handlers in report order. reached marks
	// those that some case reached, and asserted those that some case
	// reached and asserted.
	keys     []covKey
	reached  map[covKey]bool
	asserted map[covKey]bool
}

// covKey tells a handler from a step of the same label.
type covKey struct {
	handler bool
	label   string
}

// coverageGaps aggregates the coverage of the completed cases of each DAG
// file, in the order the files first appear.
type coverageGaps struct {
	dags []*dagCoverage
}

// add records the coverage of one completed case of the DAG file dag.
func (g *coverageGaps) add(dag string, cov []stepCoverage) {
	if len(cov) == 0 {
		return
	}
	// A symbolic link and its target are one DAG file.
	key := dag
	if abs, err := filepath.Abs(dag); err == nil {
		key = abs
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	i := slices.IndexFunc(g.dags, func(d *dagCoverage) bool { return d.key == key })
	if i < 0 {
		g.dags = append(g.dags, &dagCoverage{key: key, dag: dag, reached: map[covKey]bool{}, asserted: map[covKey]bool{}})
		i = len(g.dags) - 1
	}
	d := g.dags[i]
	for _, s := range cov {
		k := covKey{s.handler, s.label}
		if !slices.Contains(d.keys, k) {
			d.keys = append(d.keys, k)
		}
		if s.reached {
			d.reached[k] = true
		}
		if s.asserted {
			d.asserted[k] = true
		}
	}
}

// jsonCoverage is the coverage gaps of one DAG file in the JSON report.
type jsonCoverage struct {
	DAG        string   `json:"dag"`
	NotReached []string `json:"not_reached,omitempty"`
	Unasserted []string `json:"unasserted,omitempty"`
}

// gaps returns the DAGs that have a gap.
func (g *coverageGaps) gaps() []jsonCoverage {
	var out []jsonCoverage
	for _, d := range g.dags {
		gap := jsonCoverage{DAG: d.dag}
		for _, k := range d.keys {
			switch {
			case !d.reached[k]:
				gap.NotReached = append(gap.NotReached, k.label)
			case !d.asserted[k]:
				gap.Unasserted = append(gap.Unasserted, k.label)
			}
		}
		if len(gap.NotReached)+len(gap.Unasserted) > 0 {
			out = append(out, gap)
		}
	}
	return out
}

// writeCoverage writes the coverage gaps of the text report.
func (r *testReport) writeCoverage() {
	for _, gap := range r.gaps.gaps() {
		var parts []string
		if n := len(gap.NotReached); n > 0 {
			parts = append(parts, fmt.Sprintf("%d not reached", n))
		}
		if n := len(gap.Unasserted); n > 0 {
			parts = append(parts, fmt.Sprintf("%d reached but unasserted", n))
		}
		r.writeHeadline(labelCover, styleDim, r.color.paint(styleDim, gap.DAG+": "+strings.Join(parts, ", ")))
		if !r.verbose {
			continue
		}
		if len(gap.NotReached) > 0 {
			r.writeDetail(styleDim, "Not reached: "+strings.Join(gap.NotReached, ", ")+".")
		}
		if len(gap.Unasserted) > 0 {
			r.writeDetail(styleDim, "Reached but unasserted: "+strings.Join(gap.Unasserted, ", ")+".")
		}
	}
}
