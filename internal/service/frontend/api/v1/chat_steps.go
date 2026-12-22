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
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// SendDAGRunStepMessage sends a person's message to a waiting chat step.
func (a *API) SendDAGRunStepMessage(ctx context.Context, request api.SendDAGRunStepMessageRequestObject) (api.SendDAGRunStepMessageResponseObject, error) {
	target := chatstep.Target{Root: ir.NewDAGRunRef(request.Name, request.DagRunId), Step: request.StepName}
	result, err := a.sendChatMessage(ctx, target, request.Body)
	if err != nil {
		return nil, err
	}
	return api.SendDAGRunStepMessage200JSONResponse{DagRunId: request.DagRunId, StepName: request.StepName, Resumed: result.Resumed}, nil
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
	return api.SendSubDAGRunStepMessage200JSONResponse{DagRunId: request.SubDAGRunId, StepName: request.StepName, Resumed: result.Resumed}, nil
}

// EndDAGRunStepChat ends the chat of a waiting chat step.
func (a *API) EndDAGRunStepChat(ctx context.Context, request api.EndDAGRunStepChatRequestObject) (api.EndDAGRunStepChatResponseObject, error) {
	target := chatstep.Target{Root: ir.NewDAGRunRef(request.Name, request.DagRunId), Step: request.StepName}
	result, err := a.endChat(ctx, target)
	if err != nil {
		return nil, err
	}
	return api.EndDAGRunStepChat200JSONResponse{DagRunId: request.DagRunId, StepName: request.StepName, Resumed: result.Resumed}, nil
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
	return api.EndSubDAGRunStepChat200JSONResponse{DagRunId: request.SubDAGRunId, StepName: request.StepName, Resumed: result.Resumed}, nil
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
		Resumer:          apiChatResumer{a},
		QueueStore:       a.resumeWatchStore(ctx),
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

// apiChatResumer resumes a DAG-run after a chat action as the approval
// gate's actions resume it.
type apiChatResumer struct {
	a *API
}

func (r apiChatResumer) ResumeRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, action chatstep.TakenAction) error {
	return r.a.resumeWaitingDAGRun(withTakenAction(ctx, action), ref, status)
}

// ResumeSubRun resumes the sub DAG-run, which resumeSubDAGRun finds under its
// storage root again.
func (r apiChatResumer) ResumeSubRun(ctx context.Context, root, _ ir.DAGRunRef, subDAGRunID string, action chatstep.TakenAction) error {
	return r.a.resumeSubDAGRun(withTakenAction(ctx, action), root, subDAGRunID)
}

func (r apiChatResumer) ResumeResolvedSubRun(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action chatstep.TakenAction) error {
	return r.a.resumeResolvedSubDAGRun(withTakenAction(ctx, action), root, storageRoot, subDAGRunID, stepName)
}

// chatActionError maps an error of a chat action to its response: 404 for a
// missing run or step, 409 for a run or step that does not wait for the
// action, and 400 for an action that the step refuses. Other errors, such
// as a refused permission, pass through.
func chatActionError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, chatstep.ErrRunNotFound), errors.Is(err, chatstep.ErrStepNotFound):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	case errors.Is(err, queue.ErrRetryStaleLatest):
		return staleManualResumeError()
	case errors.Is(err, chatstep.ErrConflict), errors.Is(err, dagrun.ErrChatNotWaiting):
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	case errors.Is(err, dagrun.ErrNotChatStep), errors.Is(err, dagrun.ErrInvalidChatMessage):
		return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: err.Error()}
	default:
		return err
	}
}
