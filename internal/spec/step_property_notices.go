// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// stepPropertyNotices reports the short ${id.property} step references that no
// run can resolve.
type stepPropertyNotices struct {
	dag     *ir.DAG
	outputs *stepOutputNoticeContext
	// envScopes holds the env scope of each step by its path.
	envScopes map[string]*cmnvalue.EnvScope
	// stepsByName holds the top-level steps by name.
	stepsByName map[string]ir.Step
	// takenNames holds the name and ID of every step, foreach body steps and
	// handlers included.
	takenNames map[string]struct{}
	sink       cmnvalue.ValueReferenceNoticeSink
}

func reportStepPropertyReferences(
	dag *ir.DAG,
	outputs *stepOutputNoticeContext,
	envScopes map[string]*cmnvalue.EnvScope,
	sink cmnvalue.ValueReferenceNoticeSink,
) {
	n := stepPropertyNotices{
		dag:         dag,
		outputs:     outputs,
		envScopes:   envScopes,
		stepsByName: make(map[string]ir.Step, len(dag.Steps)),
		takenNames:  make(map[string]struct{}),
		sink:        sink,
	}
	for _, step := range dag.Steps {
		n.stepsByName[step.Name] = step
	}
	walkSteps(dag, func(step ir.Step, _ string) {
		n.takenNames[step.Name] = struct{}{}
		n.takenNames[step.ID] = struct{}{}
	})
	for _, field := range ReferenceFields(dag) {
		if !runsAfterSteps(field) || field.Field.IsTemplateScript() {
			continue
		}
		for _, ref := range field.Field.StepPropertyReferences(field.Value) {
			n.report(field, ref)
		}
	}
}

// report reports ref unless it reads the owning step, or its name is bound to
// another value, whose JSON a run reads the path from.
func (n *stepPropertyNotices) report(field ReferenceField, ref cmnvalue.StepPropertyReference) {
	if ref.StepID == field.OwnerStepID || n.outputs.binds(ref.StepID, field.OwnerStepPath, n.envScopes[field.OwnerStepPath]) {
		return
	}
	reason, cause := n.unknownStep(field, ref)
	if producer, ok := n.outputs.stepsByID[ref.StepID]; ok {
		if reason, cause = unknownOutputField(producer, ref); cause == "" {
			reason, cause = n.missingDependency(field, producer)
		}
	}
	if cause != "" {
		cmnvalue.ReportPreservedReferenceNotice(n.sink, field.noticeFieldPath(), ref.Expression, reason, cause)
	}
}

// unknownStep explains a reference to a name that no step has and that is
// close to a step ID. Any other unknown name may be a value that only a run
// supplies, such as a dotenv entry, and gets no notice.
func (n *stepPropertyNotices) unknownStep(field ReferenceField, ref cmnvalue.StepPropertyReference) (cmnvalue.ValueReferenceNoticeReason, string) {
	if _, ok := n.takenNames[ref.StepID]; ok || isForeachItemScopeFieldPath(field.noticeFieldPath()) {
		return "", ""
	}
	ids := slices.DeleteFunc(sortedKeys(n.outputs.stepsByID), func(id string) bool { return id == field.OwnerStepID })
	id := stringutil.Closest(ref.StepID, ids)
	if id == "" {
		return "", ""
	}
	return cmnvalue.ValueReferenceReasonUnknownStepID,
		fmt.Sprintf("no step has the id %s. Did you mean ${%s%s}?", ref.StepID, id, ref.Path)
}

// unknownOutputField explains a reference to an output field that the step
// never publishes.
func unknownOutputField(producer ir.Step, ref cmnvalue.StepPropertyReference) (cmnvalue.ValueReferenceNoticeReason, string) {
	names, closed := outputFieldNames(producer, ref.Property)
	if ref.Field == "" || !closed || slices.Contains(names, ref.Field) {
		return "", ""
	}
	cause := fmt.Sprintf("step %s publishes no %s.%s.", ref.StepID, ref.Property, ref.Field)
	if name := stringutil.Closest(ref.Field, names); name != "" {
		prefix := "." + ref.Property + "."
		cause += fmt.Sprintf(" Did you mean ${%s%s%s%s}?", ref.StepID, prefix, name, ref.Path[len(prefix)+len(ref.Field):])
	}
	return cmnvalue.ValueReferenceReasonUnknownOutputName, cause
}

// outputFieldNames returns the top-level fields of the captured output or of
// the published outputs of a step. It reports false when only a run reveals
// them, as for string-form output, which may hold any JSON.
func outputFieldNames(step ir.Step, property string) ([]string, bool) {
	switch {
	case property == "outputs":
		names := make([]string, 0, len(step.Outputs))
		for _, output := range step.Outputs {
			names = append(names, output.Name)
		}
		return names, len(names) > 0 && !publishesRuntimeOnlyOutputs(step)
	case property != "output":
		return nil, false
	case step.HasStructuredOutput():
		return sortedKeys(step.StructuredOutput), true
	default:
		properties, ok := step.OutputSchema["properties"].(map[string]any)
		return sortedKeys(properties), ok && schemaForbidsExtraProperties(step.OutputSchema)
	}
}

// missingDependency explains a reference to a step that is not ordered before
// the top-level step owning the field. A step reads only the steps it depends
// on, directly or not.
func (n *stepPropertyNotices) missingDependency(field ReferenceField, producer ir.Step) (cmnvalue.ValueReferenceNoticeReason, string) {
	// An agent picks the order of its steps, and a build DAG gains edges from
	// matching file paths when a run plans it. The edges of a DAG that failed
	// to build are incomplete.
	if n.dag.Type == ir.TypeAgent || n.dag.Type == ir.TypeBuild || len(n.dag.BuildErrors) > 0 || !inferredDependencyField(field) {
		return "", ""
	}
	owner := n.dag.Steps[field.topLevelStepIndex]
	stepByName := func(name string) (ir.Step, bool) {
		step, ok := n.stepsByName[name]
		return step, ok
	}
	if owner.Name == producer.Name || reachesStep(stepByName, owner.Name, producer.Name) {
		return "", ""
	}
	if reachesStep(stepByName, producer.Name, owner.Name) {
		return cmnvalue.ValueReferenceReasonMissingDependency,
			fmt.Sprintf("step %s runs after step %s.", producer.ID, owner.Name)
	}
	cause := fmt.Sprintf("step %s does not depend on step %s.", owner.Name, producer.ID)
	if n.dag.Type == ir.TypeGraph {
		cause += fmt.Sprintf(" Add %s to its depends.", producer.ID)
	}
	return cmnvalue.ValueReferenceReasonMissingDependency, cause
}
