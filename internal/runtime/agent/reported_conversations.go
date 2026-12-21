// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
)

// reportedConversations are the conversations of a run whose status goes to
// the coordinator, which accepts a turn only of the attempt that the run's
// latest status names (RFC 040 "Turns"). A turn starts once report has
// made sure that the coordinator holds a status of the run's attempt.
type reportedConversations struct {
	dagrun.RunConversations
	report func(context.Context) error
}

func (c reportedConversations) Open(ctx context.Context, name string) (dagrun.Conversation, error) {
	conv, err := c.RunConversations.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	return reportedConversation{Conversation: conv, report: c.report}, nil
}

type reportedConversation struct {
	dagrun.Conversation
	report func(context.Context) error
}

func (c reportedConversation) StartTurn(ctx context.Context, req dagrun.StartTurnRequest) (dagrun.ConversationHead, error) {
	if err := c.report(ctx); err != nil {
		return dagrun.ConversationHead{}, fmt.Errorf("report the status of the run before its turn: %w", err)
	}
	return c.Conversation.StartTurn(ctx, req)
}
