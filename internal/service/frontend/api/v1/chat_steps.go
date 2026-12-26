// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// SendDAGRunStepMessage sends a person's message to a waiting chat step.
func (a *API) SendDAGRunStepMessage(ctx context.Context, request api.SendDAGRunStepMessageRequestObject) (api.SendDAGRunStepMessageResponseObject, error) {
	target := chatstep.Target{Root: ir.NewDAGRunRef(request.Name, request.DagRunId), Step: request.StepName}
	result, err := a.sendChatMessage(ctx, target, request.Body)
	if err != nil {
		return nil, err
	}
	return api.SendDAGRunStepMessage200JSONResponse(chatStepActionResponse(request.DagRunId, request.StepName, result)), nil
}

// SendSubDAGRunStepMessage sends a person's message to a waiting chat step
// of a sub DAG-run.
func (a *API) SendSubDAGRunStepMessage(ctx context.Context, request api.SendSubDAGRunStepMessageRequestObject) (api.SendSubDAGRunStepMessageResponseObject, error) {
	target := chatstep.Target{
		Root:        ir.NewDAGRunRef(request.Name, request.DagRunId),
		SubDAGRunID: request.SubDAGRunId,
		Step:        request.StepName,
	}
	result, err := a.sendChatMessage(ctx, target, request.Body)
	if err != nil {
		return nil, err
	}
	return api.SendSubDAGRunStepMessage200JSONResponse(chatStepActionResponse(request.SubDAGRunId, request.StepName, result)), nil
}

// EndDAGRunStepChat ends the chat of a waiting chat step.
func (a *API) EndDAGRunStepChat(ctx context.Context, request api.EndDAGRunStepChatRequestObject) (api.EndDAGRunStepChatResponseObject, error) {
	target := chatstep.Target{Root: ir.NewDAGRunRef(request.Name, request.DagRunId), Step: request.StepName}
	result, err := a.endChat(ctx, target)
	if err != nil {
		return nil, err
	}
	return api.EndDAGRunStepChat200JSONResponse(chatStepActionResponse(request.DagRunId, request.StepName, result)), nil
}

// EndSubDAGRunStepChat ends the chat of a waiting chat step of a sub
// DAG-run.
func (a *API) EndSubDAGRunStepChat(ctx context.Context, request api.EndSubDAGRunStepChatRequestObject) (api.EndSubDAGRunStepChatResponseObject, error) {
	target := chatstep.Target{
		Root:        ir.NewDAGRunRef(request.Name, request.DagRunId),
		SubDAGRunID: request.SubDAGRunId,
		Step:        request.StepName,
	}
	result, err := a.endChat(ctx, target)
	if err != nil {
		return nil, err
	}
	return api.EndSubDAGRunStepChat200JSONResponse(chatStepActionResponse(request.SubDAGRunId, request.StepName, result)), nil
}

// SetDAGRunStepHold puts a step on hold or releases it.
func (a *API) SetDAGRunStepHold(ctx context.Context, request api.SetDAGRunStepHoldRequestObject) (api.SetDAGRunStepHoldResponseObject, error) {
	target := chatstep.Target{Root: ir.NewDAGRunRef(request.Name, request.DagRunId), Step: request.StepName}
	if err := a.setStepHold(ctx, target, request.Body); err != nil {
		return nil, err
	}
	return api.SetDAGRunStepHold200Response{}, nil
}

// SetSubDAGRunStepHold puts a step of a sub DAG-run on hold or releases it.
func (a *API) SetSubDAGRunStepHold(ctx context.Context, request api.SetSubDAGRunStepHoldRequestObject) (api.SetSubDAGRunStepHoldResponseObject, error) {
	target := chatstep.Target{
		Root:        ir.NewDAGRunRef(request.Name, request.DagRunId),
		SubDAGRunID: request.SubDAGRunId,
		Step:        request.StepName,
	}
	if err := a.setStepHold(ctx, target, request.Body); err != nil {
		return nil, err
	}
	return api.SetSubDAGRunStepHold200Response{}, nil
}

func (a *API) setStepHold(ctx context.Context, target chatstep.Target, body *api.SetStepHoldRequest) error {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return err
	}
	workspaceName, err := a.workspaceNameForDAGRun(ctx, target.Root)
	if err != nil {
		return err
	}
	if err := a.requireExecuteForWorkspace(ctx, workspaceName); err != nil {
		return err
	}
	if body.Hold == nil {
		return badRequest("hold is required")
	}
	_, err = a.chatStepService(ctx).SetHold(a.withEventContext(ctx), target, *body.Hold, chatActor(ctx))
	return chatActionError(err)
}

func chatStepActionResponse(dagRunID, stepName string, result chatstep.Result) api.ChatStepActionResponse {
	return api.ChatStepActionResponse{
		DagRunId: dagRunID, StepName: stepName, Resumed: result.Resumed, WorkerWait: toDAGRunCondition(result.WorkerWait),
	}
}

func (a *API) sendChatMessage(ctx context.Context, target chatstep.Target, body *api.SendStepMessageRequest) (chatstep.Result, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return chatstep.Result{}, err
	}
	var message string
	if body != nil {
		message = body.Message
	}
	result, err := a.chatStepService(ctx).Send(a.withEventContext(ctx), target, message, chatActor(ctx))
	return result, chatActionError(err)
}

func (a *API) endChat(ctx context.Context, target chatstep.Target) (chatstep.Result, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return chatstep.Result{}, err
	}
	result, err := a.chatStepService(ctx).End(a.withEventContext(ctx), target, chatActor(ctx))
	return result, chatActionError(err)
}

func (a *API) chatStepService(ctx context.Context) *chatstep.Service {
	return &chatstep.Service{
		DAGRunRepository: a.dagRunRepository,
		ProcRepository:   a.procRepository,
		Owner:            &a.dagRunMgr,
		Resumer:          apiChatResumer{a},
		Watches:          a.resumeWatches(ctx),
		Authorize:        a.requireDAGRunStatusExecute,
		Audit: func(ctx context.Context, action string, details map[string]any) {
			a.logAudit(ctx, audit.CategoryDAG, action, details)
		},
	}
}

func chatActor(ctx context.Context) chatstep.Actor {
	name, id := manualActionSubject(ctx)
	return chatstep.Actor{Name: name, ID: id}
}

// apiChatResumer resumes a DAG-run after an action on a step that waits.
type apiChatResumer struct {
	a *API
}

func (r apiChatResumer) ResumeRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, action chatstep.TakenAction) error {
	return r.a.resumeWaitingDAGRun(withTakenAction(ctx, action), ref, status)
}

func (r apiChatResumer) ResumeSubRun(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action chatstep.TakenAction) error {
	ctx = withTakenAction(ctx, action)
	switch {
	case action.Ended:
		_, err := r.a.resumeSubDAGRunAncestors(ctx, root, subDAGRunID, stepName, dagrun.RetryLeafReuse)
		return err
	case action.Alone:
		return r.a.resumeSubDAGRunAlone(ctx, root, subDAGRunID)
	}
	return r.a.resumeSubDAGRun(ctx, root, storageRoot, subDAGRunID, stepName)
}

// chatActionError maps an error of a chat action to its response: 404 for a
// missing run, step, or question of an agent, 409 for a run or step that does
// not wait for the action and for a missing worker that the run cannot wait
// for, 504 for a running run that did not answer, 503 for a resume that no
// scheduler would take, and 400 for an action that the step refuses. Other
// errors, such as a refused permission, pass through.
func chatActionError(err error) error {
	wait, waits := errors.AsType[*pathresume.WorkerWait](err)
	switch {
	case err == nil:
		return nil
	case waits:
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: "Nothing was saved: " + wait.Error()}
	case errors.Is(err, chatstep.ErrRunNotFound), errors.Is(err, chatstep.ErrStepNotFound), errors.Is(err, dagrun.ErrInteractionNotFound):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	case errors.Is(err, chatstep.ErrPending):
		return &Error{HTTPStatus: http.StatusGatewayTimeout, Code: api.ErrorCodeTimeout, Message: err.Error()}
	case errors.Is(err, queue.ErrRetryStaleLatest):
		return staleManualResumeError()
	case errors.Is(err, queue.ErrNoScheduler):
		return &Error{HTTPStatus: http.StatusServiceUnavailable, Code: api.ErrorCodeInternalError,
			Message: "Nothing was saved: no scheduler is running to resume the DAG-run. Start one and try again."}
	case errors.Is(err, chatstep.ErrConflict):
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	case errors.Is(err, dagrun.ErrNotChatStep), errors.Is(err, dagrun.ErrInvalidChatMessage):
		return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: err.Error()}
	default:
		return err
	}
}
