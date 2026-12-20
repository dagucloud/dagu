// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// Audit actions of chat steps. A step of a sub DAG-run records them with
// subDAGAuditPrefix.
const (
	auditChatMessage  = "dag_step_chat_message"
	auditChatEnd      = "dag_step_chat_end"
	subDAGAuditPrefix = "sub_"
)

// chatStepTarget names the step of a chat action: a step of a root DAG-run,
// or of one of its sub DAG-runs when subDAGRunID is set.
type chatStepTarget struct {
	rootRef     ir.DAGRunRef
	subDAGRunID string
	stepName    string
}

// chatAction is a person's action on a waiting chat step.
type chatAction struct {
	// audit is the audit action for a step of a root DAG-run.
	audit string
	// details are the audit details that the action adds.
	details map[string]any
	// check reports why the action cannot apply to node.
	check func(node *ir.Node) error
	// apply changes node, a step of the latest status.
	apply func(node *ir.Node) error
	// resume reports whether the run resumes once the action applied to
	// node in status.
	resume func(target chatStepTarget, status *ir.DAGRunStatus, node *ir.Node) bool
}

// SendDAGRunStepMessage sends a person's message to a waiting chat step.
func (a *API) SendDAGRunStepMessage(ctx context.Context, request api.SendDAGRunStepMessageRequestObject) (api.SendDAGRunStepMessageResponseObject, error) {
	target := chatStepTarget{rootRef: ir.NewDAGRunRef(request.Name, request.DagRunId), stepName: request.StepName}
	resumed, err := a.applyChatAction(ctx, target, sendChatMessageAction(ctx, request.Body))
	if err != nil {
		return nil, err
	}
	return api.SendDAGRunStepMessage200JSONResponse{DagRunId: request.DagRunId, StepName: request.StepName, Resumed: resumed}, nil
}

// SendSubDAGRunStepMessage sends a person's message to a waiting chat step
// of a sub DAG-run.
func (a *API) SendSubDAGRunStepMessage(ctx context.Context, request api.SendSubDAGRunStepMessageRequestObject) (api.SendSubDAGRunStepMessageResponseObject, error) {
	target := chatStepTarget{
		rootRef:     ir.NewDAGRunRef(request.Name, request.DagRunId),
		subDAGRunID: request.SubDAGRunId,
		stepName:    request.StepName,
	}
	resumed, err := a.applyChatAction(ctx, target, sendChatMessageAction(ctx, request.Body))
	if err != nil {
		return nil, err
	}
	return api.SendSubDAGRunStepMessage200JSONResponse{DagRunId: request.SubDAGRunId, StepName: request.StepName, Resumed: resumed}, nil
}

// EndDAGRunStepChat ends the chat of a waiting chat step.
func (a *API) EndDAGRunStepChat(ctx context.Context, request api.EndDAGRunStepChatRequestObject) (api.EndDAGRunStepChatResponseObject, error) {
	target := chatStepTarget{rootRef: ir.NewDAGRunRef(request.Name, request.DagRunId), stepName: request.StepName}
	resumed, err := a.applyChatAction(ctx, target, endChatAction(ctx))
	if err != nil {
		return nil, err
	}
	return api.EndDAGRunStepChat200JSONResponse{DagRunId: request.DagRunId, StepName: request.StepName, Resumed: resumed}, nil
}

// EndSubDAGRunStepChat ends the chat of a waiting chat step of a sub
// DAG-run.
func (a *API) EndSubDAGRunStepChat(ctx context.Context, request api.EndSubDAGRunStepChatRequestObject) (api.EndSubDAGRunStepChatResponseObject, error) {
	target := chatStepTarget{
		rootRef:     ir.NewDAGRunRef(request.Name, request.DagRunId),
		subDAGRunID: request.SubDAGRunId,
		stepName:    request.StepName,
	}
	resumed, err := a.applyChatAction(ctx, target, endChatAction(ctx))
	if err != nil {
		return nil, err
	}
	return api.EndSubDAGRunStepChat200JSONResponse{DagRunId: request.SubDAGRunId, StepName: request.StepName, Resumed: resumed}, nil
}

// sendChatMessageAction stores the message of body, from the caller, for the
// next turn, which a resume runs.
func sendChatMessageAction(ctx context.Context, body *api.SendStepMessageRequest) chatAction {
	var content string
	if body != nil {
		content = body.Message
	}
	by, byID := manualActionSubject(ctx)
	message := ir.ChatMessage{Content: content, By: by, ByID: byID, At: time.Now().UTC().Format(time.RFC3339)}
	return chatAction{
		audit:   auditChatMessage,
		details: map[string]any{"message_bytes": len(content)},
		check: func(node *ir.Node) error {
			if err := dagrun.CheckChatAction(node); err != nil {
				return err
			}
			return dagrun.CheckChatMessage(content)
		},
		apply: func(node *ir.Node) error {
			return dagrun.SendChatMessage(node, message)
		},
		resume: func(chatStepTarget, *ir.DAGRunStatus, *ir.Node) bool { return true },
	}
}

// endChatAction ends the chat on behalf of the caller. The run resumes when
// the step succeeded and that lets a step run.
func endChatAction(ctx context.Context) chatAction {
	by, byID := manualActionSubject(ctx)
	return chatAction{
		audit: auditChatEnd,
		check: dagrun.CheckChatAction,
		apply: func(node *ir.Node) error {
			return dagrun.EndChat(node, by, byID, time.Now())
		},
		resume: func(target chatStepTarget, status *ir.DAGRunStatus, node *ir.Node) bool {
			if node.Status != ir.NodeSucceeded {
				return false
			}
			// Child runs resume only after every manual step is resolved.
			if target.subDAGRunID != "" {
				return !hasWaitingSteps(status.Nodes)
			}
			return humantask.ApprovalResumeReady(status)
		},
	}
}

// applyChatAction applies action to the chat step of target in the run's
// latest status, resumes the run when the action needs it, and audits it.
// A resume that fails restores the step and fails the request.
func (a *API) applyChatAction(ctx context.Context, target chatStepTarget, action chatAction) (bool, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return false, err
	}
	mutationRef, status, err := a.loadChatStepRun(ctx, target)
	if err != nil {
		return false, err
	}
	idx := findStepByName(status.Nodes, target.stepName)
	if idx < 0 {
		return false, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in DAG-run %s", target.stepName, status.DAGRunID)}
	}
	if err := action.check(status.Nodes[idx]); err != nil {
		return false, chatActionError(err)
	}

	var original *ir.DAGRunStatus
	updated, swapped, err := a.compareAndSwapManualStatus(ctx, mutationRef, status, func(latest *ir.DAGRunStatus) error {
		latestIdx := findStepByName(latest.Nodes, target.stepName)
		if latestIdx < 0 {
			return fmt.Errorf("step %s not found in DAG-run %s", target.stepName, latest.DAGRunID)
		}
		original, err = cloneManualStatus(latest)
		if err != nil {
			return fmt.Errorf("serialize status for chat rollback: %w", err)
		}
		return action.apply(latest.Nodes[latestIdx])
	})
	if err != nil {
		if !isManualStatusMutationError(err) {
			return false, fmt.Errorf("error persisting chat action: %w", err)
		}
		return false, chatActionError(err)
	}
	if !swapped {
		return false, chatConflict("DAG-run state changed before the chat action could be applied")
	}

	node := updated.Nodes[findStepByName(updated.Nodes, target.stepName)]
	resumed := action.resume(target, updated, node)
	if resumed {
		if err := a.resumeChatRun(ctx, target, mutationRef, updated); err != nil {
			logger.Error(ctx, "Failed to resume DAG-run after chat action, rolling back", tag.Error(err))
			if applied, cloneErr := cloneManualStatus(updated); cloneErr != nil {
				logger.Error(ctx, "Failed to serialize chat action for rollback", tag.Error(cloneErr))
			} else if rollbackErr := a.rollbackPushBack(ctx, mutationRef, applied, original); rollbackErr != nil {
				logger.Error(ctx, "Failed to roll back chat action", tag.Error(rollbackErr))
			}
			if errors.Is(err, queue.ErrRetryStaleLatest) {
				return false, staleManualResumeError()
			}
			return false, fmt.Errorf("failed to resume DAG-run after chat action: %w", err)
		}
		logger.Info(ctx, "DAG-run resumed after chat action",
			tag.RunID(updated.DAGRunID),
			slog.String("step", target.stepName),
			slog.String("action", action.audit),
		)
	}
	a.logChatAction(ctx, target, action, resumed)
	return resumed, nil
}

// loadChatStepRun reads the settled status of the DAG-run of target and
// checks that the caller may run it and that it waits. It returns the
// reference to change the status through.
func (a *API) loadChatStepRun(ctx context.Context, target chatStepTarget) (ir.DAGRunRef, *ir.DAGRunStatus, error) {
	if target.subDAGRunID == "" {
		status, err := a.dagRunMgr.GetSavedStatus(ctx, target.rootRef)
		if err != nil {
			return ir.DAGRunRef{}, nil, dagRunLookupError(err, "dag-run ID %s not found for DAG %s", target.rootRef.ID, target.rootRef.Name)
		}
		if err := a.requireDAGRunStatusExecute(ctx, status); err != nil {
			return ir.DAGRunRef{}, nil, err
		}
		attempt, err := a.dagRunRepository.FindAttempt(ctx, target.rootRef)
		if err != nil {
			return ir.DAGRunRef{}, nil, dagRunLookupError(err, "dag-run ID %s not found for DAG %s", target.rootRef.ID, target.rootRef.Name)
		}
		status, err = a.waitForManualStepMutationReady(ctx, attempt, status)
		if err != nil {
			return ir.DAGRunRef{}, nil, fmt.Errorf("error waiting for dag-run to settle: %w", err)
		}
		if status.Status != ir.Waiting {
			return ir.DAGRunRef{}, nil, chatConflict("dag-run is not waiting (status: %s)", status.Status)
		}
		return target.rootRef, status, nil
	}

	mutationRef, status, err := a.getReferencedDAGRunStatusWithRef(ctx, target.rootRef, target.subDAGRunID, "")
	if err != nil {
		return ir.DAGRunRef{}, nil, dagRunLookupError(err, "sub DAG-run ID %s not found", target.subDAGRunID)
	}
	if err := a.requireDAGRunStatusExecute(ctx, status); err != nil {
		return ir.DAGRunRef{}, nil, err
	}
	attempt, err := a.getReferencedAttempt(ctx, target.rootRef, target.subDAGRunID, status.Name)
	if err != nil {
		return ir.DAGRunRef{}, nil, dagRunLookupError(err, "sub DAG-run ID %s not found", target.subDAGRunID)
	}
	status, err = a.waitForManualStepMutationReady(ctx, attempt, status)
	if err != nil {
		return ir.DAGRunRef{}, nil, fmt.Errorf("error waiting for sub DAG-run to settle: %w", err)
	}
	if status.Status != ir.Waiting {
		return ir.DAGRunRef{}, nil, chatConflict("sub DAG-run is not waiting (status: %s)", status.Status)
	}
	// Ending the chat can resume the root run, so the caller needs the
	// permission to run it too.
	rootStatus, err := a.dagRunMgr.GetSavedStatus(ctx, target.rootRef)
	if err != nil {
		return ir.DAGRunRef{}, nil, fmt.Errorf("error reading root dag-run status: %w", err)
	}
	if err := a.requireDAGRunStatusExecute(ctx, rootStatus); err != nil {
		return ir.DAGRunRef{}, nil, err
	}
	if mutationRef == target.rootRef && rootStatus.Status != ir.Waiting {
		return ir.DAGRunRef{}, nil, chatConflict("root dag-run is not waiting (status: %s)", rootStatus.Status)
	}
	return mutationRef, status, nil
}

// resumeChatRun resumes the DAG-run of target after a chat action, as the
// approval gate's actions resume it: a sub DAG-run whose chat ended resumes
// with the ancestors that wait on it.
func (a *API) resumeChatRun(ctx context.Context, target chatStepTarget, mutationRef ir.DAGRunRef, status *ir.DAGRunStatus) error {
	if target.subDAGRunID == "" {
		return a.resumeWaitingDAGRun(ctx, target.rootRef, status)
	}
	node := status.Nodes[findStepByName(status.Nodes, target.stepName)]
	if node.Status == ir.NodeSucceeded {
		return a.resumeResolvedSubDAGRun(ctx, target.rootRef, mutationRef, target.subDAGRunID, target.stepName)
	}
	return a.resumeSubDAGRun(ctx, target.rootRef, target.subDAGRunID)
}

func (a *API) logChatAction(ctx context.Context, target chatStepTarget, action chatAction, resumed bool) {
	details := map[string]any{
		"dag_name":   target.rootRef.Name,
		"dag_run_id": target.rootRef.ID,
		"step_name":  target.stepName,
		"resumed":    resumed,
	}
	maps.Copy(details, action.details)
	name := action.audit
	if target.subDAGRunID != "" {
		details["sub_dag_run_id"] = target.subDAGRunID
		name = subDAGAuditPrefix + name
	}
	a.logAudit(ctx, audit.CategoryDAG, name, details)
}

// chatActionError maps a refused chat action to its response: 409 for a step
// that does not wait for a message, and 400 otherwise.
func chatActionError(err error) error {
	if errors.Is(err, dagrun.ErrChatNotWaiting) {
		return chatConflict("%s", err.Error())
	}
	return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: err.Error()}
}

func chatConflict(format string, args ...any) error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: fmt.Sprintf(format, args...)}
}
