// Copyright (C) 2026 Yota Hamada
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
// A child takes no mocks and no real, so no field of the case handles its
// sources. dag is the tested DAG of c.
func CheckRealChildren(dag *ir.DAG, c Case, resolve func(name string) (*ir.DAG, error)) []Finding {
	var findings []Finding
	for _, t := range indexSteps(dag).all {
		if !c.runsReal(t) || !startsChildRun(*t.step) {
			continue
		}
		label := t.label
		if t.handler == "" {
			label = "step " + label
		}
		name := t.step.SubDAG.Name
		if strings.Contains(name, "$") {
			findings = append(findings, Finding{Source: label, Message: fmt.Sprintf(
				"Step %q runs child DAG %s, which is known only during the run, so the step needs a mock.", t.label, name)})
			continue
		}
		child, err := resolve(name)
		if err != nil {
			findings = append(findings, Finding{Source: label, Message: fmt.Sprintf(
				"Step %q runs child DAG %q, which cannot be resolved, so the step needs a mock: %v.", t.label, name, err)})
			continue
		}
		check := checker{child: fmt.Sprintf("In child DAG %q, which step %q runs for real, ", name, t.label)}
		check.checkDAG(child, Handling{}, true)
		for _, f := range check.findings {
			message := strings.TrimSuffix(f.Message, ".") + fmt.Sprintf("; mock step %q instead.", t.label)
			findings = append(findings, Finding{Source: label + ", child " + name + ", " + f.Source, Message: message})
		}
	}
	return findings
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
