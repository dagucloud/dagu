// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// GetDAGRunStepSettableOutputs lists the outputs that an update of the status
// of a step can set.
func (a *API) GetDAGRunStepSettableOutputs(ctx context.Context, request api.GetDAGRunStepSettableOutputsRequestObject) (api.GetDAGRunStepSettableOutputsResponseObject, error) {
	attempt, node, notFound, err := a.findVisibleStep(ctx, request.Name, request.DagRunId, request.StepName)
	if err != nil {
		return nil, err
	}
	if notFound != "" {
		return api.GetDAGRunStepSettableOutputs404JSONResponse{Code: api.ErrorCodeNotFound, Message: notFound}, nil
	}
	outputs, err := settableOutputs(ctx, attempt, node)
	if err != nil {
		return nil, err
	}
	return api.GetDAGRunStepSettableOutputs200JSONResponse(outputs), nil
}

// GetSubDAGRunStepSettableOutputs lists the outputs that an update of the
// status of a step of a sub DAG-run can set.
func (a *API) GetSubDAGRunStepSettableOutputs(ctx context.Context, request api.GetSubDAGRunStepSettableOutputsRequestObject) (api.GetSubDAGRunStepSettableOutputsResponseObject, error) {
	notFound := func(message string) (api.GetSubDAGRunStepSettableOutputsResponseObject, error) {
		return api.GetSubDAGRunStepSettableOutputs404JSONResponse{Code: api.ErrorCodeNotFound, Message: message}, nil
	}
	root := ir.NewDAGRunRef(request.Name, request.DagRunId)
	attempt, err := a.getReferencedAttempt(ctx, root, request.SubDAGRunId, "")
	if err != nil {
		if !isDAGRunLookupNotFound(err) {
			return nil, err
		}
		return notFound(fmt.Sprintf("sub dag-run ID %s not found for DAG %s", request.SubDAGRunId, request.Name))
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("error reading sub dag-run status: %w", err)
	}
	if err := a.requireDAGRunStatusVisible(ctx, status); err != nil {
		return nil, err
	}
	node := findStepOutputsNode(status, request.StepName)
	if node == nil {
		return notFound(fmt.Sprintf("step %s not found in sub dag-run %s", request.StepName, request.SubDAGRunId))
	}
	outputs, err := settableOutputs(ctx, attempt, node)
	if err != nil {
		return nil, err
	}
	return api.GetSubDAGRunStepSettableOutputs200JSONResponse(outputs), nil
}

func settableOutputs(ctx context.Context, attempt dagrun.Attempt, node *ir.Node) (api.StepSettableOutputs, error) {
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return api.StepSettableOutputs{}, fmt.Errorf("error reading the definition of the dag-run: %w", err)
	}
	step := node.Step
	readers := spec.StepOutputReaders(dag, step)
	workflowOutputs := make(map[string]bool)
	for _, output := range dag.Outputs {
		if step.ID != "" && output.Step == step.ID {
			workflowOutputs[output.Output] = true
		}
	}
	read := slices.Concat(slices.Collect(maps.Keys(readers)), slices.Collect(maps.Keys(workflowOutputs)))
	slices.Sort(read)

	outputs := []api.StepSettableOutput{}
	for _, name := range runtimepkg.SuppliableOutputs(step, read) {
		output := api.StepSettableOutput{
			Name: name,
			Json: slices.ContainsFunc(step.Outputs, func(declaration ir.StepOutputDeclaration) bool {
				return declaration.Name == name && declaration.Type == ir.StepDeclaredOutputTypeJSON
			}),
			ReadBy:         append([]string{}, readers[name]...),
			WorkflowOutput: workflowOutputs[name],
		}
		value, masked, stored := storedStepOutput(node, name)
		output.Stored = stored
		if stored && !masked && len(value) <= maxStepOutputBytes {
			output.Value = &value
		}
		outputs = append(outputs, output)
	}
	return api.StepSettableOutputs{Outputs: outputs}, nil
}

// storedStepOutput returns the value that a reference to the named output of
// the step reads, and whether a secret in it is masked.
func storedStepOutput(node *ir.Node, name string) (value string, masked, stored bool) {
	data := stepOutputsData(node)
	if value, stored = data.StepOutputsValueMap()[name]; stored {
		masked = node.MaskedOutputs.HasPublished(name)
	} else if name == node.Step.Output {
		value, stored = outputVariableValue(data)
		masked = node.MaskedOutputs.HasVariable(name) || node.MaskedOutputs.HasCaptured()
	}
	// Runs stored before masking was recorded per output hold masked text
	// without a record.
	return value, masked || strings.Contains(value, masking.DefaultMaskString), stored
}
