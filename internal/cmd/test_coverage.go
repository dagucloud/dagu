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
	// reached is set when the step or handler did not stay not_started.
	reached bool
	// asserted is set when the case's expect has a step assertion for it.
	asserted bool
}

// coverage returns the coverage of the steps in DAG order, then the
// handlers, from the case's run and the expect it was checked against.
func (c *testCase) coverage(expect dagtest.Expect, status *ir.DAGRunStatus) []stepCoverage {
	one := func(label string, s dagtest.StepExpect) stepCoverage {
		cov := stepCoverage{label: label}
		// Any attempt of the run, a retry included, may have started it.
		cov.reached = slices.ContainsFunc(append(slices.Clone(c.ended), status), func(st *ir.DAGRunStatus) bool {
			return nodeStatusToken(expectedNode(st, c.waited, s)) != notStartedToken
		})
		cov.asserted = slices.ContainsFunc(expect.Steps, func(e dagtest.StepExpect) bool {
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

// dagCoverage is the coverage gaps of one tested DAG file.
type dagCoverage struct {
	// key identifies the DAG file with symbolic links resolved, and dag
	// names it in the report.
	key        string
	dag        string
	labels     []string
	reached    map[string]bool
	unasserted map[string]bool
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
	if resolved, err := filepath.EvalSymlinks(dag); err == nil {
		key = resolved
	}
	i := slices.IndexFunc(g.dags, func(d *dagCoverage) bool { return d.key == key })
	if i < 0 {
		g.dags = append(g.dags, &dagCoverage{key: key, dag: dag, reached: map[string]bool{}, unasserted: map[string]bool{}})
		i = len(g.dags) - 1
	}
	d := g.dags[i]
	for _, s := range cov {
		if !slices.Contains(d.labels, s.label) {
			d.labels = append(d.labels, s.label)
		}
		if s.reached {
			d.reached[s.label] = true
			if !s.asserted {
				d.unasserted[s.label] = true
			}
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
		for _, label := range d.labels {
			if !d.reached[label] {
				gap.NotReached = append(gap.NotReached, label)
			}
			if d.unasserted[label] {
				gap.Unasserted = append(gap.Unasserted, label)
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
