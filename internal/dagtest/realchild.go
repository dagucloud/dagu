// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest

import (
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// CheckRealChildren returns what makes the child DAGs that the real steps of
// c start in the case invalid (Spec 101): a child that resolve cannot find
// before the run, and every source of the fail-closed rule in a child it
// finds. resolve returns the child DAG of a name as its run would load it.
// A child step is handled only by the case's children entry for the calling
// step. dag is the tested DAG of c.
func CheckRealChildren(dag *ir.DAG, c Case, resolve func(name string) (*ir.DAG, error)) []Finding {
	entries, findings := checkChildKeys(dag, c)
	for _, t := range indexSteps(dag).all {
		if !c.runsReal(t) || !startsChildRun(*t.step) {
			continue
		}
		label := t.label
		if t.handler == "" {
			label = "step " + label
		}
		cc, hasEntry := entries[t.step]
		name := t.step.SubDAG.Name
		if strings.Contains(name, "$") {
			message := fmt.Sprintf("Step %q runs child DAG %s, which is known only during the run, so the step needs a mock.", t.label, name)
			if hasEntry {
				message = fmt.Sprintf("Field children.%s names step %q, whose child DAG %s is known only during the run.", cc.key, t.label, name)
			}
			findings = append(findings, Finding{Source: label, Message: message})
			continue
		}
		child, err := resolve(name)
		if err != nil {
			findings = append(findings, Finding{Source: label, Message: fmt.Sprintf(
				"Step %q runs child DAG %q, which cannot be resolved, so the step needs a mock: %v.", t.label, name, err)})
			continue
		}
		check := checker{child: fmt.Sprintf("In child DAG %q, which step %q runs for real, ", name, t.label)}
		handling := Handling{}
		if hasEntry {
			key := "children." + cc.key
			_, errs := BuildChildScripts(child, cc.ChildCase)
			findings = append(findings, childFindings(key, errs)...)
			findings = append(findings, checkChildDispatch(key, t.label, t.step.WorkerSelector, child)...)
			handling = childHandling(child, cc.ChildCase)
			check.mocks, check.real = handling.Mocks, toSet(handling.Real)
		}
		check.checkDAG(child, handling, true)
		for i, f := range check.findings {
			findings = append(findings, Finding{Source: label + ", child " + name + ", " + f.Source, Message: childFix(f.Message, t.label, cc.key, check.sources[i].kind)})
		}
	}
	return findings
}

// childFix ends a finding of a child DAG with how the case handles it: the
// parent step takes a mock, or, for a source a child config can handle, the
// child step takes a mock or runs for real.
func childFix(message, step, key string, kind sourceKind) string {
	message = strings.TrimSuffix(message, ".")
	switch {
	case key == "", kind == sourceParam, kind == sourceSecret, kind == sourceDAGPrecondition:
		return message + fmt.Sprintf("; mock step %q instead.", step)
	default:
		return message + fmt.Sprintf("; mock it under children.%s.mocks, run it for real under children.%s.real, or mock step %q instead.", key, key, step)
	}
}

// runsReal reports whether the case runs the step or handler for real.
func (c Case) runsReal(t *stepTarget) bool {
	if t.handler != "" {
		return c.Handlers[t.handler].Real
	}
	return c.Steps[t.step.Name].Real
}

// startsChildRun reports whether the step runs a child DAG in the run that
// starts it, as dag.run and parallel do. dag.enqueue only queues its child.
func startsChildRun(step ir.Step) bool {
	return step.SubDAG != nil && step.ExecutorConfig.Type != ir.ExecutorTypeDAGEnqueue
}
