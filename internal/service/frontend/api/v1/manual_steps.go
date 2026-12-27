// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var errManualStepHumanTask = errors.New("human-task state requires the human-task completion API")

func manualActionSubject(ctx context.Context) (name, id string) {
	user, ok := auth.UserFromContext(ctx)
	if !ok || user == nil {
		return "", ""
	}
	return user.Username, user.ID
}

func (a *API) compareAndSwapManualStatus(
	ctx context.Context,
	mutationRef ir.DAGRunRef,
	status *ir.DAGRunStatus,
	mutate func(*ir.DAGRunStatus) error,
) (*ir.DAGRunStatus, bool, error) {
	if status == nil {
		return nil, false, errors.New("manual step status is nil")
	}
	targetRef := status.DAGRun()
	if targetRef.Zero() {
		return nil, false, errors.New("manual step DAG-run identity is incomplete")
	}
	var options persis.DAGRunCompareAndSwapOptions
	if mutationRef != targetRef {
		options.RootDAGRun = mutationRef
	}
	return a.dagRunRepository.CompareAndSwapLatestAttemptStatus(
		a.withEventContext(ctx),
		targetRef,
		status.AttemptID,
		status.Status,
		mutate,
		options,
	)
}

// decideStep decides the approval gate of a step of a DAG-run, or of its sub
// DAG-run subDAGRunID when that is set.
func (a *API) decideStep(ctx context.Context, name, dagRunID, subDAGRunID, stepName string, reviewed *int, decision dagrun.Decision) (chatstep.Result, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return chatstep.Result{}, err
	}
	target := chatstep.Target{Root: ir.NewDAGRunRef(name, dagRunID), SubDAGRunID: subDAGRunID, Step: stepName, Iteration: reviewed}
	result, err := a.chatStepService(ctx).Decide(a.withEventContext(ctx), target, decision, chatActor(ctx))
	_, refused := errors.AsType[dagrun.DecisionRefusal](err)
	runText, stepText := fmt.Sprintf("dag-run ID %s not found for DAG %s", dagRunID, name), "DAG "+name
	if subDAGRunID != "" {
		runText, stepText = fmt.Sprintf("sub DAG-run ID %s not found", subDAGRunID), "sub DAG-run "+subDAGRunID
	}
	switch {
	case refused:
		return result, badRequest("%s", err.Error())
	case errors.Is(err, chatstep.ErrRunNotFound):
		return result, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: runText}
	case errors.Is(err, chatstep.ErrStepNotFound):
		return result, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound,
			Message: fmt.Sprintf("step %s not found in %s", stepName, stepText)}
	}
	return result, chatActionError(err)
}
