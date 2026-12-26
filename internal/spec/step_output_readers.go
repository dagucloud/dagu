// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"slices"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StepOutputReaders returns the names of the steps and lifecycle handlers of
// the DAG that read each output of the step, by output name. The output
// variable of the step is one of its outputs. A foreach step stands for the
// steps of its body.
func StepOutputReaders(dag *ir.DAG, step ir.Step) map[string][]string {
	readers := make(map[string][]string)
	for _, field := range ReferenceFields(dag) {
		if !runsAfterSteps(field) || field.Field.IsTemplateScript() || isForeachItemFieldPath(field.noticeFieldPath()) {
			continue
		}
		reader := field.OwnerStepName
		if field.topLevelStepIndex >= 0 {
			reader = dag.Steps[field.topLevelStepIndex].Name
		}
		if reader == step.Name {
			continue
		}
		for _, name := range field.outputsReadFrom(step) {
			if !slices.Contains(readers[name], reader) {
				readers[name] = append(readers[name], reader)
			}
		}
	}
	return readers
}

// outputsReadFrom returns the names of the outputs of the step that the field reads.
func (f ReferenceField) outputsReadFrom(step ir.Step) []string {
	var names []string
	readsVariable := false
	if step.ID != "" {
		for _, ref := range f.Field.StepOutputReferences(f.Value) {
			if ref.StepName == step.ID {
				names = append(names, ref.Path[0])
			}
		}
		for _, ref := range f.Field.StepPropertyReferences(f.Value) {
			switch {
			case ref.StepID != step.ID:
			case ref.Property == "outputs" && ref.Field != "":
				names = append(names, ref.Field)
			case ref.Property == "output":
				readsVariable = true
			}
		}
	}
	if step.Output == "" {
		return names
	}
	readsVariable = readsVariable ||
		slices.Contains(cmnvalue.EnvReferenceNames(f.Value), step.Output) ||
		slices.ContainsFunc(f.Field.JSONPathReferences(f.Value), func(ref cmnvalue.JSONPathReference) bool {
			return ref.Name == step.Output
		})
	if readsVariable {
		names = append(names, step.Output)
	}
	return names
}
