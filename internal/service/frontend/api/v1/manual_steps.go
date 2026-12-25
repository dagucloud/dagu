// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var (
	errManualStepNotApproval = errors.New("manual step is not an approval")
	errManualStepHumanTask   = errors.New("human-task state requires the human-task completion API")
	errManualStepChat        = errors.New("chat step waits for a message; end its chat before its approval")
	errManualStepOnHold      = errors.New("step is on hold; release it first")
)

const manualStepRollbackTimeout = 10 * time.Second

type manualStatusMutationError struct {
	cause error
}

func (e *manualStatusMutationError) Error() string {
	return e.cause.Error()
}

func (e *manualStatusMutationError) Unwrap() error {
	return e.cause
}

func isManualStatusMutationError(err error) bool {
	var mutationErr *manualStatusMutationError
	return errors.As(err, &mutationErr)
}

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
	wrappedMutate := func(latest *ir.DAGRunStatus) error {
		if err := mutate(latest); err != nil {
			return &manualStatusMutationError{cause: err}
		}
		return nil
	}
	return a.dagRunRepository.CompareAndSwapLatestAttemptStatus(
		a.withEventContext(ctx),
		targetRef,
		status.AttemptID,
		status.Status,
		wrappedMutate,
		options,
	)
}

func cloneManualStatus(status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	data, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var clone ir.DAGRunStatus
	if err := json.Unmarshal(data, &clone); err != nil {
		return nil, err
	}
	return &clone, nil
}

func (a *API) rollbackPushBack(
	ctx context.Context,
	mutationRef ir.DAGRunRef,
	applied *ir.DAGRunStatus,
	original *ir.DAGRunStatus,
) error {
	if applied == nil || original == nil {
		return errors.New("push-back rollback status is nil")
	}

	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), manualStepRollbackTimeout)
	defer cancel()
	_, swapped, err := a.compareAndSwapManualStatus(rollbackCtx, mutationRef, applied, func(latest *ir.DAGRunStatus) error {
		return dagrun.RevertPushBack(latest, original, applied)
	})
	if err != nil {
		return err
	}
	if !swapped {
		return errors.New("DAG-run state changed before push-back could be rolled back")
	}
	return nil
}

func requireApprovalNode(node *ir.Node, stepName string) error {
	if node == nil || node.Step.HumanTask != nil {
		return fmt.Errorf("%w: step %s is a human task", errManualStepHumanTask, stepName)
	}
	if node.Step.Approval == nil {
		return fmt.Errorf("%w: step %s does not have approval configuration", errManualStepNotApproval, stepName)
	}
	if node.Hold != nil {
		return fmt.Errorf("%w: step %s", errManualStepOnHold, stepName)
	}
	// The approval gate of a chat step opens when its chat ends.
	if dagrun.ChatWaiting(node) {
		return fmt.Errorf("%w: step %s", errManualStepChat, stepName)
	}
	return nil
}
