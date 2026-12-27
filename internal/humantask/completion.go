// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package humantask

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Complete validates and durably completes one human task, then queues the run when possible.
func (s *Service) Complete(ctx context.Context, request CompleteRequest) (Result, error) {
	s.defaults()
	if s.DAGRunRepository == nil {
		return Result{}, errorf(ErrorInternal, "DAG-run repository is not configured")
	}
	request.StepID = strings.TrimSpace(request.StepID)
	if request.StepID == "" {
		return Result{}, errorf(ErrorInvalid, "human task step ID must not be empty")
	}

	target, err := s.loadTarget(ctx, request.DAGName, request.DAGRunID, request.StepID)
	if err != nil {
		return Result{}, err
	}
	node, err := findNodeByID(target.status.Nodes, request.StepID)
	if err != nil {
		return Result{}, err
	}
	completion, outputsValue, err := prepareCompletion(target.dag, node, request.Input)
	if err != nil {
		return Result{}, err
	}

	decision := dagrun.Decision{Outcome: dagrun.OutcomeCompleted, TaskInput: completion.Canonical, ActorID: request.CompletedByID}
	if outputsValue != "" {
		decision.TaskOutputs = &outputsValue
	}
	updated, running, err := s.decide(ctx, target, decision, request.CompletedBy, func(node *ir.Node) error {
		switch {
		case !nodeCompleted(node):
			return checkExpectedIteration(request.StepID, request.ExpectedIteration, node.ApprovalIteration)
		case !bytes.Equal(node.HumanTaskInput, completion.Canonical):
			return errorf(ErrorConflict, "human task step %q was already completed with different input", request.StepID)
		}
		return errAlreadyDecided
	})
	switch {
	case errors.Is(err, errAlreadyDecided):
		return s.queueCompletedTaskResume(ctx, target.withStatus(updated))
	case err != nil:
		return Result{}, err
	}
	result := resultFor(updated, request.StepID, false)
	if running {
		result.Running, result.ResumeRequested = true, true
		return result, nil
	}
	return s.enqueueResume(ctx, target.withStatus(updated), result)
}

func (s *Service) queueCompletedTaskResume(ctx context.Context, target *target) (Result, error) {
	result := resultFor(target.status, target.stepID, true)
	return s.enqueueResume(ctx, target, result)
}
