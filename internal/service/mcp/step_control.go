// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// settableStepStatuses holds the statuses that set_status gives a step.
var settableStepStatuses = map[string]daguapi.NodeStatus{
	string(daguapi.NodeStatusLabelSucceeded):          daguapi.NodeStatusSuccess,
	string(daguapi.NodeStatusLabelPartiallySucceeded): daguapi.NodeStatusPartialSuccess,
	string(daguapi.NodeStatusLabelSkipped):            daguapi.NodeStatusSkipped,
	string(daguapi.NodeStatusLabelFailed):             daguapi.NodeStatusFailed,
}

// isStepControlAction reports whether action steers a step that does not wait
// for a person's answer: it holds or releases the step, or sets its status.
func isStepControlAction(action string) bool {
	switch action {
	case executeActionHold, executeActionRelease, executeActionSetStatus:
		return true
	default:
		return false
	}
}

// isStepAction reports whether action always acts on one step.
func isStepAction(action string) bool {
	return isWaitingStepAction(action) || isStepControlAction(action)
}

func stepControlMessage(input executeInput) string {
	switch input.Action {
	case executeActionHold:
		return "Dagu execute action completed. Step " + input.StepName + " does not start until it is released."
	case executeActionRelease:
		return "Dagu execute action completed. Step " + input.StepName + " is not on hold anymore."
	default:
		return "Dagu execute action completed. Step " + input.StepName + " has the status " + input.Status + "."
	}
}

// remainingStepsMessage tells how to go on when output, recorded after a
// set_status, shows a run that ended before the steps that the failure blocked.
func remainingStepsMessage(input executeInput, output map[string]any) string {
	status, ok := output["status"].(daguapi.Status)
	if !ok || input.Action != executeActionSetStatus {
		return ""
	}
	if ended := ir.Status(status); ended != ir.Failed && ended != ir.Aborted {
		return ""
	}
	return " The run has ended. Retry it without stepName to run the steps that have not succeeded."
}

// controlStep applies a hold, release, or set_status action to its step.
func (svc *Service) controlStep(ctx context.Context, input executeInput) error {
	// Unlike a hold, a release and a set_status let the run go past a point that
	// a person may have to decide.
	if input.Action != executeActionHold {
		if err := svc.allowRemoteApproval(ctx); err != nil {
			return err
		}
	}
	if input.Action == executeActionSetStatus {
		return svc.setStepStatus(ctx, input)
	}
	return svc.setStepHold(ctx, input)
}

func (svc *Service) setStepHold(ctx context.Context, input executeInput) error {
	hold := input.Action == executeActionHold
	body := &daguapi.SetStepHoldRequest{Hold: &hold}
	var err error
	if input.SubDAGRunID == "" {
		_, err = svc.apiIn(ctx).SetDAGRunStepHold(ctx, daguapi.SetDAGRunStepHoldRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName, Body: body,
		})
	} else {
		_, err = svc.apiIn(ctx).SetSubDAGRunStepHold(ctx, daguapi.SetSubDAGRunStepHoldRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName, Body: body,
		})
	}
	return err
}

func (svc *Service) setStepStatus(ctx context.Context, input executeInput) error {
	outputs, inputErr := stepOutputs(input.Outputs)
	if inputErr != nil {
		return inputErr
	}
	body := &daguapi.UpdateStepStatusRequest{
		Status:    settableStepStatuses[input.Status],
		Outputs:   outputs,
		FailureId: stringPtr(input.FailureID),
	}
	if body.Status == daguapi.NodeStatusSuccess {
		if err := svc.requireReadOutputs(ctx, input, outputs); err != nil {
			return err
		}
	}

	var (
		resp any
		err  error
	)
	if input.SubDAGRunID == "" {
		resp, err = svc.apiIn(ctx).UpdateDAGRunStepStatus(ctx, daguapi.UpdateDAGRunStepStatusRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName, Body: body,
		})
	} else {
		resp, err = svc.apiIn(ctx).UpdateSubDAGRunStepStatus(ctx, daguapi.UpdateSubDAGRunStepStatusRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName, Body: body,
		})
	}
	if err != nil {
		return err
	}
	return stepStatusResult(resp)
}

// stepOutputs decodes the values of set_status, which a step publishes as
// strings.
func stepOutputs(raw json.RawMessage) (*map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var values map[string]*string
	err := json.Unmarshal(raw, &values)
	// A null is a nil pointer here. Decoded into a string, it would be an empty
	// value, which goes on without one.
	if err != nil || slices.Contains(slices.Collect(maps.Values(values)), nil) {
		return nil, executeInputError("Values of outputs must be strings; write a number, an object, or a list as JSON text.", executeFieldOutputs)
	}
	outputs := make(map[string]string, len(values))
	for name, value := range values {
		outputs[name] = *value
	}
	return &outputs, nil
}

// requireReadOutputs refuses to mark the step of input successful while the
// workflow reads an output of it that has no value, in the step or in outputs:
// the steps that read it would go on with nothing.
func (svc *Service) requireReadOutputs(ctx context.Context, input executeInput, outputs *map[string]string) error {
	settable, err := svc.settableOutputs(ctx, input)
	if err != nil {
		return err
	}
	var (
		missing []daguapi.StepSettableOutput
		reads   []string
	)
	for _, output := range settable {
		supplied := false
		if outputs != nil {
			_, supplied = (*outputs)[output.Name]
		}
		readers := slices.Clone(output.ReadBy)
		if output.WorkflowOutput {
			readers = append(readers, "the workflow outputs")
		}
		if supplied || output.Stored || len(readers) == 0 {
			continue
		}
		missing = append(missing, output)
		reads = append(reads, output.Name+" (read by "+strings.Join(readers, ", ")+")")
	}
	if len(missing) == 0 {
		return nil
	}
	return &executeToolError{
		Code: executeErrorInvalidToolInput,
		Message: "Nothing changed: the workflow reads outputs of step " + input.StepName + " that have no value: " +
			strings.Join(reads, "; ") + ". Pass them in outputs. For one that is not needed, pass an empty string, or null as text when its json is true.",
		Field:   executeFieldOutputs,
		Details: map[string]any{"outputs": missing},
	}
}

func (svc *Service) settableOutputs(ctx context.Context, input executeInput) ([]daguapi.StepSettableOutput, error) {
	var (
		resp any
		err  error
	)
	if input.SubDAGRunID == "" {
		resp, err = svc.apiIn(ctx).GetDAGRunStepSettableOutputs(ctx, daguapi.GetDAGRunStepSettableOutputsRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName,
		})
	} else {
		resp, err = svc.apiIn(ctx).GetSubDAGRunStepSettableOutputs(ctx, daguapi.GetSubDAGRunStepSettableOutputsRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName,
		})
	}
	if err != nil {
		return nil, err
	}
	switch r := resp.(type) {
	case daguapi.GetDAGRunStepSettableOutputs200JSONResponse:
		return r.Outputs, nil
	case daguapi.GetSubDAGRunStepSettableOutputs200JSONResponse:
		return r.Outputs, nil
	case daguapi.GetDAGRunStepSettableOutputs404JSONResponse:
		return nil, stepDecisionError(http.StatusNotFound, daguapi.Error(r))
	case daguapi.GetSubDAGRunStepSettableOutputs404JSONResponse:
		return nil, stepDecisionError(http.StatusNotFound, daguapi.Error(r))
	default:
		return nil, fmt.Errorf("unexpected settable outputs response %T", resp)
	}
}

// stepStatusResult turns a status update response into nil for success or into
// an API error carrying the response's HTTP status.
func stepStatusResult(resp any) error {
	switch r := resp.(type) {
	case *daguapi.UpdateDAGRunStepStatus200Response, *daguapi.UpdateSubDAGRunStepStatus200Response:
		return nil
	case *daguapi.UpdateDAGRunStepStatus400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.UpdateDAGRunStepStatus404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.UpdateSubDAGRunStepStatus400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.UpdateSubDAGRunStepStatus404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	default:
		return fmt.Errorf("unexpected step status response %T", resp)
	}
}
