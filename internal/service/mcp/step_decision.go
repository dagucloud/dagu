// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// isWaitingStepAction reports whether action acts on a step that waits for a
// person: it decides the step or takes part in its chat.
func isWaitingStepAction(action string) bool {
	switch action {
	case executeActionApprove, executeActionReject, executeActionPushBack:
		return true
	default:
		return isChatAction(action)
	}
}

func waitingStepMessage(input executeInput) string {
	verb := "approved"
	switch input.Action {
	case executeActionSendMessage:
		return "Dagu execute action completed. The next turn of step " + input.StepName + " answers the message."
	case executeActionEndChat:
		return "Dagu execute action completed. The chat of step " + input.StepName + " has ended."
	case executeActionReject:
		verb = "rejected"
	case executeActionPushBack:
		verb = "pushed back"
	}
	return "Dagu execute action completed. Step " + input.StepName + " was " + verb + "."
}

// allowRemoteDecision refuses a decision from Dagu Cloud unless this server
// allows remote approvals, and one not tied to the attempt it was read from.
func (svc *Service) allowRemoteDecision(ctx context.Context, input executeInput) error {
	if svc.remote == nil {
		return nil
	}
	if !svc.remote.approvals(ctx) {
		return &frontendapi.Error{
			HTTPStatus: http.StatusForbidden,
			Code:       daguapi.ErrorCodeForbidden,
			Message:    "Completing human tasks from Dagu Cloud is off on this server. A Dagu administrator turns it on in Settings.",
		}
	}
	if input.AttemptID == "" {
		return executeInputError("The attemptId field is required for "+input.Action+" from Dagu Cloud.", executeFieldAttemptID)
	}
	return nil
}

// decideWaitingStep applies an approve, reject, or push_back decision to the
// named step through the REST handler that owns the step's kind of wait: its
// approval gate or its human task.
func (svc *Service) decideWaitingStep(ctx context.Context, input executeInput) error {
	node, err := svc.waitingStep(ctx, input)
	if err != nil {
		return err
	}
	if node.Step.HumanTask != nil {
		stepID := ""
		if node.Step.Id != nil {
			stepID = *node.Step.Id
		}
		return svc.decideHumanTask(ctx, input, stepID)
	}
	return svc.decideApproval(ctx, input)
}

// decidedRun reads the run that owns the step of input, and refuses it when it
// is not at the attempt the caller expects.
func (svc *Service) decidedRun(ctx context.Context, input executeInput) (daguapi.DAGRunDetails, error) {
	run, err := svc.readRun(ctx, runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubDAGRunID})
	if err != nil {
		return daguapi.DAGRunDetails{}, err
	}

	if input.AttemptID != "" {
		current := ""
		if run.AttemptId != nil {
			current = *run.AttemptId
		}
		if current != input.AttemptID {
			return daguapi.DAGRunDetails{}, &executeToolError{
				Code:    executeErrorConflict,
				Message: fmt.Sprintf("The DAG-run is at attempt %s, not %s; read the run again before deciding.", current, input.AttemptID),
				Details: map[string]any{"attemptId": current},
			}
		}
	}
	return run, nil
}

// readRun reads the details of the run at addr.
func (svc *Service) readRun(ctx context.Context, addr runAddress) (daguapi.DAGRunDetails, error) {
	var (
		raw any
		err error
	)
	if addr.subRunID == "" {
		raw, err = svc.apiIn(ctx).GetDAGRunDetailsData(ctx, addr.name+"/"+addr.dagRunID)
	} else {
		raw, err = svc.apiIn(ctx).GetSubDAGRunDetailsData(ctx, addr.name+"/"+addr.dagRunID+"/"+addr.subRunID)
	}
	if err != nil {
		return daguapi.DAGRunDetails{}, err
	}
	return dagRunDetailsFromResponse(raw)
}

// waitingStep returns the step of input once it is known to wait for a person
// in the attempt the caller expects.
func (svc *Service) waitingStep(ctx context.Context, input executeInput) (daguapi.Node, error) {
	run, err := svc.decidedRun(ctx, input)
	if err != nil {
		return daguapi.Node{}, err
	}
	for _, node := range run.Nodes {
		if node.Step.Name != input.StepName {
			continue
		}
		if node.Status != daguapi.NodeStatusWaiting {
			return daguapi.Node{}, &executeToolError{
				Code:    executeErrorConflict,
				Message: fmt.Sprintf("Step %s is not waiting for a person (status: %s).", input.StepName, node.StatusLabel),
				Details: map[string]any{"stepStatus": node.Status, "stepStatusLabel": node.StatusLabel},
			}
		}
		return node, nil
	}
	return daguapi.Node{}, &executeToolError{
		Code:    executeErrorResourceNotFound,
		Message: fmt.Sprintf("Step %s was not found in the DAG-run.", input.StepName),
		Field:   executeFieldStepName,
	}
}

func (svc *Service) decideApproval(ctx context.Context, input executeInput) error {
	name := daguapi.DAGName(input.Name)
	dagRunID := daguapi.DAGRunId(input.DAGRunID)
	stepName := daguapi.StepName(input.StepName)

	var (
		resp any
		err  error
	)
	switch input.Action {
	case executeActionApprove:
		inputs, inputErr := approvalInputs(input.Inputs)
		if inputErr != nil {
			return inputErr
		}
		body := &daguapi.ApproveStepRequest{Inputs: inputs}
		if input.SubDAGRunID == "" {
			resp, err = svc.apiIn(ctx).ApproveDAGRunStep(ctx, daguapi.ApproveDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, StepName: stepName, Body: body,
			})
		} else {
			resp, err = svc.apiIn(ctx).ApproveSubDAGRunStep(ctx, daguapi.ApproveSubDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, SubDAGRunId: input.SubDAGRunID, StepName: stepName, Body: body,
			})
		}
	case executeActionReject:
		body := &daguapi.RejectStepRequest{Reason: stringPtr(input.Reason)}
		if input.SubDAGRunID == "" {
			resp, err = svc.apiIn(ctx).RejectDAGRunStep(ctx, daguapi.RejectDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, StepName: stepName, Body: body,
			})
		} else {
			resp, err = svc.apiIn(ctx).RejectSubDAGRunStep(ctx, daguapi.RejectSubDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, SubDAGRunId: input.SubDAGRunID, StepName: stepName, Body: body,
			})
		}
	case executeActionPushBack:
		inputs, inputErr := approvalInputs(input.Inputs)
		if inputErr != nil {
			return inputErr
		}
		body := &daguapi.PushBackStepRequest{Inputs: inputs}
		if input.SubDAGRunID == "" {
			resp, err = svc.apiIn(ctx).PushBackDAGRunStep(ctx, daguapi.PushBackDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, StepName: stepName, Body: body,
			})
		} else {
			resp, err = svc.apiIn(ctx).PushBackSubDAGRunStep(ctx, daguapi.PushBackSubDAGRunStepRequestObject{
				Name: name, DagRunId: dagRunID, SubDAGRunId: input.SubDAGRunID, StepName: stepName, Body: body,
			})
		}
	}
	if err != nil {
		return err
	}
	return stepDecisionResult(resp)
}

// approvalInputs decodes approval-gate values, which the gate receives as
// strings.
func approvalInputs(raw json.RawMessage) (*map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var inputs map[string]string
	if err := json.Unmarshal(raw, &inputs); err != nil {
		return nil, executeInputError("Approval gate inputs must be string values.", executeFieldInputs)
	}
	return &inputs, nil
}

// decideHumanTask completes or pushes back a human task. Human tasks have no
// reject operation.
func (svc *Service) decideHumanTask(ctx context.Context, input executeInput, stepID string) error {
	if input.Action == executeActionReject {
		return executeInputError(
			"Step "+input.StepName+" is a human task, which cannot be rejected; use approve to complete it or push_back to send it back.",
			executeFieldAction,
		)
	}

	raw := input.Inputs
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	taskInput, err := humantask.ParseJSONInput(raw)
	if err != nil {
		return executeInputError(err.Error(), executeFieldInputs)
	}
	ctx = frontendapi.WithHumanTaskInput(ctx, taskInput)
	body := daguapi.HumanTaskInput(taskInput.Values)

	var resp any
	if input.Action == executeActionApprove {
		resp, err = svc.apiIn(ctx).CompleteHumanTask(ctx, daguapi.CompleteHumanTaskRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepId: stepID, Body: &body,
		})
	} else {
		resp, err = svc.apiIn(ctx).PushBackHumanTask(ctx, daguapi.PushBackHumanTaskRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepId: stepID, Body: &body,
		})
	}
	if err != nil {
		return err
	}
	return stepDecisionResult(resp)
}

// stepDecisionResult turns a step decision handler response into nil for
// success or into an API error carrying the response's HTTP status.
func stepDecisionResult(resp any) error {
	switch r := resp.(type) {
	case *daguapi.ApproveDAGRunStep200JSONResponse, daguapi.ApproveDAGRunStep200JSONResponse,
		*daguapi.ApproveSubDAGRunStep200JSONResponse, daguapi.ApproveSubDAGRunStep200JSONResponse,
		*daguapi.RejectDAGRunStep200JSONResponse, daguapi.RejectDAGRunStep200JSONResponse,
		*daguapi.RejectSubDAGRunStep200JSONResponse, daguapi.RejectSubDAGRunStep200JSONResponse,
		*daguapi.PushBackDAGRunStep200JSONResponse, daguapi.PushBackDAGRunStep200JSONResponse,
		*daguapi.PushBackSubDAGRunStep200JSONResponse, daguapi.PushBackSubDAGRunStep200JSONResponse,
		*daguapi.CompleteHumanTask200JSONResponse, daguapi.CompleteHumanTask200JSONResponse,
		*daguapi.PushBackHumanTask200JSONResponse, daguapi.PushBackHumanTask200JSONResponse:
		return nil
	case *daguapi.ApproveDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.ApproveDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.ApproveDAGRunStep503JSONResponse:
		return stepDecisionError(http.StatusServiceUnavailable, daguapi.Error(*r))
	case *daguapi.ApproveSubDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.ApproveSubDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.RejectDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.RejectDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.RejectSubDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.RejectSubDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.PushBackDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.PushBackDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.PushBackSubDAGRunStep400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.PushBackSubDAGRunStep404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.CompleteHumanTask400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.CompleteHumanTask404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.CompleteHumanTask409JSONResponse:
		return stepDecisionError(http.StatusConflict, daguapi.Error(*r))
	case *daguapi.CompleteHumanTask503JSONResponse:
		return stepDecisionError(http.StatusServiceUnavailable, daguapi.Error(*r))
	case *daguapi.PushBackHumanTask400JSONResponse:
		return stepDecisionError(http.StatusBadRequest, daguapi.Error(*r))
	case *daguapi.PushBackHumanTask404JSONResponse:
		return stepDecisionError(http.StatusNotFound, daguapi.Error(*r))
	case *daguapi.PushBackHumanTask409JSONResponse:
		return stepDecisionError(http.StatusConflict, daguapi.Error(*r))
	case *daguapi.PushBackHumanTask503JSONResponse:
		return stepDecisionError(http.StatusServiceUnavailable, daguapi.Error(*r))
	default:
		return fmt.Errorf("unexpected step decision response %T", resp)
	}
}

func stepDecisionError(status int, body daguapi.Error) error {
	return &frontendapi.Error{HTTPStatus: status, Code: body.Code, Message: body.Message}
}

// recordActionStatus records the status of the run in which input is followed,
// as recordRunStatus does, or the worker wait of its sub DAG-run when only that
// one waits for a worker.
func (svc *Service) recordActionStatus(ctx context.Context, input executeInput, dagRunID string, output map[string]any) string {
	if text := svc.recordRunStatus(ctx, input.followedRun(dagRunID), output); text != "" {
		return text
	}
	return svc.recordSubRunWait(ctx, input, dagRunID, output)
}

// recordSubRunWait adds the worker that the sub DAG-run of input waits for to
// output, and returns the text that tells it, when input is followed in the
// root. The sub DAG-run of a repeating step waits for a worker without its root.
func (svc *Service) recordSubRunWait(ctx context.Context, input executeInput, dagRunID string, output map[string]any) string {
	addr := input.followedRun(dagRunID)
	if addr.subRunID == input.SubDAGRunID {
		return ""
	}
	addr.subRunID = input.SubDAGRunID
	run, err := svc.readRun(ctx, addr)
	if err != nil {
		return ""
	}
	return recordWorkerWait("sub DAG-run", run, output)
}

// recordRunStatus adds the current status of the run at addr, and the worker
// it waits for, to output, and returns the text that tells the latter. A
// failed read leaves output unchanged, since the action itself already
// succeeded.
func (svc *Service) recordRunStatus(ctx context.Context, addr runAddress, output map[string]any) string {
	run, err := svc.readRun(ctx, addr)
	if err != nil {
		return ""
	}
	return recordRun(run, output)
}

// recordRun adds the status of run, and the worker it waits for, to output,
// and returns the text that tells the latter, or "" when it waits for none.
func recordRun(run daguapi.DAGRunDetails, output map[string]any) string {
	output["status"] = run.Status
	output["statusLabel"] = run.StatusLabel
	return recordWorkerWait("run", run, output)
}

// recordWorkerWait adds the worker that run waits for to output, and returns
// the text that tells it and calls run by name, or "" when run waits for none.
func recordWorkerWait(name string, run daguapi.DAGRunDetails, output map[string]any) string {
	delete(output, "workerWait")
	wait := workerWait(run)
	if wait == nil {
		return ""
	}
	output["workerWait"] = *wait
	worker := "a worker"
	if wait.WorkerSelector != nil {
		worker += " with " + ir.FormatWorkerSelector(*wait.WorkerSelector)
	}
	return " The " + name + " waits for " + worker + " and resumes once one is up. " + wait.Message
}

// workerWait returns the condition that tells why no worker can take run, or
// nil when it does not wait for one.
func workerWait(run daguapi.DAGRunDetails) *daguapi.DAGRunCondition {
	if run.Conditions == nil {
		return nil
	}
	for _, condition := range *run.Conditions {
		if condition.Type == ir.DAGRunConditionWorkerReady && condition.Status == daguapi.DAGRunConditionStatusFalse {
			return &condition
		}
	}
	return nil
}
