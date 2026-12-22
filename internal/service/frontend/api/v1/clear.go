// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

func (a *API) ClearStep(ctx context.Context, request api.ClearStepRequestObject) (api.ClearStepResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireAdmission(); err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil || request.DagRunId == "" || request.DagRunId == "latest" || request.AttemptId == "" || body.StepName == "" || body.ExecutionId == "" || (body.Confirmation != nil && *body.Confirmation == "") {
		return nil, badRequest("Specify the run, attempt, step and execution to clear")
	}
	attempt, _, err := a.resolveAttemptForDAGRun(ctx, request.Name, request.DagRunId)
	if err != nil {
		return nil, err
	}
	st, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, err
	}
	workspace := statusWorkspaceName(st)
	if workspace == "" {
		workspace = dagWorkspaceName(dag)
	}
	if err := a.requireExecuteForWorkspace(ctx, workspace); err != nil {
		return nil, err
	}
	if err := rejectEphemeralRun(st, "cleared"); err != nil {
		return nil, err
	}
	if st.RetryDisabled {
		return nil, retryDisabledError(queue.ErrRetryDisabled)
	}
	st, err = a.dagRunRepository.RecoverClearStartup(ctx, st, a.procRepository)
	if errors.Is(err, dagrun.ErrDAGRunActive) {
		return nil, clearConflict()
	}
	if err != nil {
		return nil, err
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	input := runtime.ClearInput{Run: ref, SourceStatus: st.Status, AttemptID: request.AttemptId, StepName: body.StepName, ExecutionID: body.ExecutionId, IncludeDownstream: body.IncludeDownstream, Confirmation: valueOf(body.Confirmation)}
	outcome := "rejected"
	if body.Confirmation != nil {
		defer func() {
			a.logAudit(context.WithoutCancel(ctx), audit.CategoryDAG, "dag_clear", map[string]any{"dag_name": ref.Name, "dag_run_id": ref.ID, "attempt_id": input.AttemptID, "step_name": input.StepName, "execution_id": input.ExecutionID, "include_downstream": input.IncludeDownstream, "result": outcome})
		}()
	}
	if st.DAGRun() != ref || !st.Parent.Zero() || (!st.Root.Zero() && st.Root != ref) || dispatch.IsRemoteWorkerID(st.WorkerID) || st.BoundWorker != "" || st.AttemptID != input.AttemptID || attempt.ID() != input.AttemptID || !runtime.ClearableDAG(dag) {
		return nil, clearConflict()
	}
	if _, err := a.inheritedRunProfileName(ctx, st.ProfileName); err != nil {
		return nil, err
	}
	if body.Confirmation == nil {
		err = a.checkNewRunPreview(ctx, dag, ref.ID)
	} else {
		err = a.checkNewRunAfter(ctx, dag, dag, ref.ID)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var result runtime.ClearResult
	var lifecycle *[]string
	if st.Status == ir.Running {
		result, err = a.dagRunMgr.ClearStep(context.WithoutCancel(ctx), input)
		if err != nil {
			outcome = "unconfirmed"
			return nil, &Error{HTTPStatus: http.StatusBadGateway, Code: api.ErrorCodeBadGateway, Message: "The owner did not confirm Clear. Refresh the run before trying again."}
		}
	} else {
		result, err = a.clearCompleted(ctx, dag, attempt, st, input)
		if err != nil {
			return nil, err
		}
		lifecycle = ptrOf(clearLifecycle(dag))
	}
	if result.Error != "" {
		return nil, &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: result.Error}
	}
	outcome = "accepted"
	return api.ClearStep200JSONResponse{Clear: result.Clear, Recheck: result.Recheck, Keep: result.Keep, Confirmation: result.Confirmation, AttemptId: ptrOf(result.AttemptID), Lifecycle: lifecycle}, nil
}

func (a *API) GetStepExecutions(ctx context.Context, request api.GetStepExecutionsRequestObject) (api.GetStepExecutionsResponseObject, error) {
	p := request.Params
	if request.DagRunId == "latest" || (p.ExecutionId == nil) != (p.AttemptId == nil) || valueOf(p.Offset) < 0 {
		return nil, badRequest("Specify a run and both attempt and execution IDs for logs")
	}
	ref := ir.NewDAGRunRef(request.Name, request.DagRunId)
	attempts, err := a.dagRunRepository.ListAttempts(ctx, ref)
	if err != nil {
		return nil, dagRunLookupError(err, "Run not found")
	}
	missing := &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: "Execution not found"}
	list := []api.StepExecution{}
	for _, attempt := range attempts {
		if p.AttemptId != nil && *p.AttemptId != attempt.ID() {
			continue
		}
		provider, ok := attempt.(attemptDirProvider)
		if !ok || provider.Dir() == "" {
			continue
		}
		st, err := attempt.ReadStatus(ctx)
		if errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if st.DAGRun() != ref || st.AttemptID != attempt.ID() {
			continue
		}
		if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(st)); err != nil {
			return nil, err
		}
		if _, err := st.NodeByName(request.StepName); err != nil {
			continue
		}
		if p.ExecutionId != nil {
			record, err := execution.For(attempt).Read(provider.Dir(), request.StepName, *p.ExecutionId)
			if err != nil {
				return nil, missing
			}
			log := record.Stdout
			if valueOf(p.Stderr) {
				log = record.Stderr
			}
			content, next, err := log.Page(valueOf(p.Offset))
			if err != nil {
				return nil, missing
			}
			return api.GetStepExecutions200JSONResponse{Content: &content, NextOffset: ptrOf(next)}, nil
		}
		records, err := execution.For(attempt).List(provider.Dir(), request.StepName)
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			list = append(list, api.StepExecution{AttemptId: attempt.ID(), ExecutionId: record.ID, StartedAt: record.StartedAt.Format(time.RFC3339Nano), ExitCode: record.ExitCode, Failed: record.Failed, Merged: record.Stdout.Path == record.Stderr.Path})
		}
	}
	if p.ExecutionId != nil || len(attempts) == 0 {
		return nil, missing
	}
	return api.GetStepExecutions200JSONResponse{Executions: &list}, nil
}
