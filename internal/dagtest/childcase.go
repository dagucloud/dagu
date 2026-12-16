// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ChildScripts is how a case handles the steps and lifecycle handlers of the
// child DAG that one calling step runs for real, keyed as Case.Steps and
// Case.Handlers are: by step name, and by handler type.
type ChildScripts struct {
	Steps    map[string]Script
	Handlers map[ir.HandlerType]Script
}

// resolveChild finds the child steps that cc names, with the field errors in
// b. The keys resolve against child alone, so a step of the parent never
// satisfies one.
func resolveChild(child *ir.DAG, cc ChildCase) (b *caseBuilder, mocks []keyedMock, real []*stepTarget) {
	b = &caseBuilder{dag: child, steps: indexSteps(child)}
	entries := make([]mockEntry, 0, len(cc.Mocks))
	for _, m := range cc.Mocks {
		entries = append(entries, mockEntry{key: m.Step, mock: m.mock})
	}
	mocks = b.resolveMocks(entries)
	for _, m := range mocks {
		if m.mock.review != nil {
			b.failField("mocks."+m.key+".review", "is not supported in a child DAG, whose waits a test cannot settle")
		}
	}
	return b, mocks, b.mergeReal(nil, cc.Real)
}

// BuildChildScripts returns the scripts of the children entry cc for child,
// and the field errors that child rejects in it.
func BuildChildScripts(child *ir.DAG, cc ChildCase) (ChildScripts, []Finding) {
	b, mocks, real := resolveChild(child, cc)
	scripts := ChildScripts{Steps: make(map[string]Script), Handlers: make(map[ir.HandlerType]Script)}
	set := func(t *stepTarget, s Script) {
		if t.handler != "" {
			scripts.Handlers[t.handler] = s
		} else {
			scripts.Steps[t.step.Name] = s
		}
	}
	for _, t := range real {
		set(t, Script{Real: true})
	}
	for _, m := range mocks {
		set(m.target, b.mockScript(m, slices.Contains(real, m.target)))
	}
	return scripts, b.errs
}

// childHandling returns the Handling that cc gives the child DAG. The case's
// default mock, params, secrets, and precondition do not apply to a child.
func childHandling(child *ir.DAG, cc ChildCase) Handling {
	_, mocks, real := resolveChild(child, cc)
	handling := Handling{Mocks: make(map[string]MockFields, len(mocks))}
	for _, m := range mocks {
		fields := mockFields(m.mock)
		fields.Review = false
		handling.Mocks[m.target.label] = fields
	}
	for _, t := range real {
		handling.Real = append(handling.Real, t.label)
	}
	return handling
}

// keyedChild is a children entry and the key it is written under.
type keyedChild struct {
	key string
	ChildCase
}

// checkChildKeys reports each children key of c that names a step that
// cannot call a child DAG with mocks: it names no step, a handler, a step
// that does not run for real, one that does not start a single child run, or
// the step of an earlier key. It returns the entries of the other keys by
// step.
func checkChildKeys(dag *ir.DAG, c Case) (map[*ir.Step]keyedChild, []Finding) {
	index := indexSteps(dag)
	entries := make(map[*ir.Step]keyedChild)
	keys := make(map[*ir.Step]string)
	var findings []Finding
	for _, key := range slices.Sorted(maps.Keys(c.Children)) {
		label := "children." + key
		fail := func(predicate string, args ...any) {
			findings = append(findings, Finding{Source: label, Message: "Field " + label + " " + fmt.Sprintf(predicate, args...) + "."})
		}
		t, ok := index.byKey[key]
		switch {
		case !ok:
			fail("names no step of the DAG")
		case t.handler != "":
			fail("names a handler; only a step can call a child DAG")
		case !c.runsReal(t):
			fail("names step %q, which does not run for real, so no child DAG runs; add it to real", t.label)
		case !startsChildRun(*t.step):
			fail("names step %q, which does not run a child DAG with dag.run", t.label)
		case t.step.Parallel != nil || t.step.Nodes != nil:
			fail("names step %q, which runs a child DAG for each item or node and takes no child mocks", t.label)
		case keys[t.step] != "":
			fail("names the same step as children.%s", keys[t.step])
		default:
			keys[t.step] = key
			entries[t.step] = keyedChild{key: key, ChildCase: c.Children[key]}
		}
	}
	return entries, findings
}

// checkChildDispatch reports why the child DAG that step runs would not run in
// this process, or that it starts a child DAG of its own: a step of a child
// takes no child config.
func checkChildDispatch(label, step string, selector map[string]string, child *ir.DAG) []Finding {
	prefix := fmt.Sprintf("Field %s names step %q, whose child DAG %q ", label, step, child.Name)
	if len(selector) == 0 {
		selector = child.WorkerSelector
	}
	var findings []Finding
	if len(selector) > 0 && !child.ForceLocal {
		findings = append(findings, Finding{Source: label, Message: prefix +
			"would run on a worker, not in this process; set worker_selector: local in it."})
	}
	index := indexSteps(child)
	for _, t := range index.all {
		for _, s := range append([]ir.Step{*t.step}, nestedBody(*t.step)...) {
			if startsChildRun(s) {
				findings = append(findings, Finding{Source: label, Message: prefix + fmt.Sprintf(
					"has step %q, which runs a child DAG; a grandchild is not supported.", stepLabel(s))})
			}
		}
	}
	return findings
}

// nestedBody returns the steps of the foreach bodies of step.
func nestedBody(step ir.Step) []ir.Step {
	if step.Foreach == nil {
		return nil
	}
	return flattenBody(step.Foreach.Steps)
}

// childFindings rewrites the field errors of a child config, labeled by their
// path in the config, to their path in the case.
func childFindings(label string, findings []Finding) []Finding {
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		full := label + "." + f.Source
		out = append(out, Finding{Source: full, Message: strings.Replace(f.Message, "Field "+f.Source, "Field "+full, 1)})
	}
	return out
}
