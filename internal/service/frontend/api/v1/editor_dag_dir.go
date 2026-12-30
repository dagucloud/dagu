// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// dagDirIssues returns the warnings of dagu validate about the folder of dag,
// the next spec of the DAG called name. A path that a step reads in the folder
// of the run while it lies beside the DAG has a fix that reads it through
// DAG_DIR. These paths are found on the disk of this server, so only a caller
// who may edit the stored DAG gets them.
func (a *API) dagDirIssues(ctx context.Context, name string, dag *ir.DAG) []api.ValidationIssue {
	if dag == nil {
		return nil
	}
	var issues []api.ValidationIssue
	onWorker := dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode)
	if warning := spec.DAGDirAccessWarning(dag, onWorker); warning != "" {
		issues = append(issues, api.ValidationIssue{
			Severity: api.ValidationIssueSeverityWarning,
			Source:   api.ValidationIssueSourceHost,
			Message:  warning,
		})
	}
	dagDir := a.editableDAGDir(ctx, name)
	if dagDir == "" {
		return issues
	}

	stepPaths := map[*ir.Step]string{}
	for i := range dag.Steps {
		stepPaths[&dag.Steps[i]] = fmt.Sprintf("steps[%d]", i)
	}
	for _, h := range handlerEvents {
		if step := h.step(&dag.HandlerOn); step != nil {
			stepPaths[step] = "handler_on." + h.event
		}
	}
	raw := parseRawDoc(dag.YamlData)
	dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
		// The editor shows a step of a foreach body on its foreach step,
		// whose own commands the fix does not find the word in.
		owner := step
		if len(foreach) > 0 {
			owner = foreach[0]
		}
		for _, p := range spec.PathsBesideDAG(dag, step, dagDir, "") {
			issue := api.ValidationIssue{
				Severity: api.ValidationIssueSeverityWarning,
				Source:   api.ValidationIssueSourceHost,
				Message:  fmt.Sprintf("step %q: %s", step.Name, p.Hint()),
				StepName: ptrOf(owner.Name),
				StepPath: ptrOf(stepPaths[owner]),
			}
			if owner == step {
				issue.FieldPath = commandFieldPath(raw, stepPaths[step])
				issue.Fix = &api.ValidationIssueFix{Find: p.Word, Replace: p.Replacement()}
			}
			issues = append(issues, issue)
		}
	})
	return issues
}

// editableDAGDir returns the folder of the file of the stored DAG called name,
// or "" when there is none, or when the caller may not edit the DAG.
func (a *API) editableDAGDir(ctx context.Context, name string) string {
	stored, err := a.dagRepository.GetMetadata(ctx, name)
	if err != nil || stored.Location == "" || a.requireDAGEdit(ctx, name, stored) != nil {
		return ""
	}
	return filepath.Dir(stored.Location)
}

// commandFieldPath returns the field of the step at stepPath that holds its
// commands, or nil when the raw document does not have the step.
func commandFieldPath(raw *rawDoc, stepPath string) *string {
	if raw == nil {
		return nil
	}
	for _, r := range slices.Concat(raw.steps, raw.handlers) {
		if r.path != stepPath {
			continue
		}
		for _, key := range []string{"run", "command", "script"} {
			if _, ok := r.entry[key]; ok {
				return ptrOf(stepPath + "." + key)
			}
		}
	}
	return nil
}
