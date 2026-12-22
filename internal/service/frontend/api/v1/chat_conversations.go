// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// stepChatMessages returns the messages of the step node of the DAG-run
// status, which attempt holds, as chatstep.StepMessages reads them. Turns
// of a shared conversation that other DAG-runs ran are returned only when
// the caller may see those runs.
func (a *API) stepChatMessages(ctx context.Context, status *ir.DAGRunStatus, node *ir.Node, attempt dagrun.Attempt) ([]api.ChatMessage, error) {
	var visible func(context.Context, ir.DAGRunRef) (bool, error)
	if a.rolesApply(ctx) {
		root := status.Root
		if root.Zero() {
			root = status.DAGRun()
		}
		visible = func(ctx context.Context, dagRun ir.DAGRunRef) (bool, error) {
			return a.turnRunVisible(ctx, root, dagRun)
		}
	}
	messages, err := chatstep.StepMessages(ctx, a.dagRunRepository.Conversations(), status.DAGRun(), node, attempt, visible)
	if err != nil {
		return nil, fmt.Errorf("error reading messages: %w", err)
	}
	return toChatMessages(messages), nil
}

// turnRunVisible reports whether the caller may see dagRun, the root
// DAG-run root or one of its sub DAG-runs. A run that no longer exists is
// not visible.
func (a *API) turnRunVisible(ctx context.Context, root, dagRun ir.DAGRunRef) (bool, error) {
	var attempt dagrun.Attempt
	var err error
	if dagRun == root {
		attempt, err = a.dagRunRepository.FindAttempt(ctx, dagRun)
	} else {
		attempt, err = a.dagRunRepository.FindSubAttempt(ctx, root, dagRun.ID)
	}
	if err != nil {
		if isDAGRunLookupNotFound(err) {
			return false, nil
		}
		return false, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return false, err
	}
	_, ok, err := a.effectiveRoleForWorkspace(ctx, statusWorkspaceName(status))
	return ok, err
}
