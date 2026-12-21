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
// status, which attempt holds, as chatstep.StepMessages reads them.
func (a *API) stepChatMessages(ctx context.Context, status *ir.DAGRunStatus, node *ir.Node, attempt dagrun.Attempt) ([]api.ChatMessage, error) {
	messages, err := chatstep.StepMessages(ctx, a.dagRunRepository.Conversations(), status.DAGRun(), node, attempt)
	if err != nil {
		return nil, fmt.Errorf("error reading messages: %w", err)
	}
	return toChatMessages(messages), nil
}
