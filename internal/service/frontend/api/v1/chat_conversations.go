// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// stepChatMessages returns the messages of the step node of the DAG-run
// status: the turns of the agent conversation of an agent.run or
// harness.run chat step, and the stored messages of any other step, which
// attempt holds. The conversation is found from attempt, with no second
// lookup of the run. It never reads the files of a conversation.
func (a *API) stepChatMessages(ctx context.Context, status *ir.DAGRunStatus, node *ir.Node, attempt dagrun.Attempt) ([]api.ChatMessage, error) {
	if !node.Step.Chat || node.Step.ExecutorConfig.Type == ir.ExecutorTypeChat {
		messages, err := attempt.ReadStepMessages(ctx, node.Step.Name)
		if err != nil {
			return nil, fmt.Errorf("error reading messages: %w", err)
		}
		return toChatMessages(messages), nil
	}
	name := dagrun.StepConversation(ir.NewDAGRunRef(status.Name, status.DAGRunID), node.Step.Name)
	conversations, err := a.dagRunRepository.Conversations().Of(dagrun.AttemptDir(attempt))
	if err != nil {
		return nil, fmt.Errorf("error opening the conversations of the run: %w", err)
	}
	conv, err := conversations.Open(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("error opening the conversation: %w", err)
	}
	turns, err := conv.Turns(ctx)
	if err != nil {
		return nil, fmt.Errorf("error reading the conversation: %w", err)
	}
	return toConversationMessages(turns), nil
}

// toConversationMessages returns each turn as a user message, its prompt
// from the person who sent it, and an assistant message, its reply. The run
// masked both when it kept the turn.
func toConversationMessages(turns []dagrun.ConversationTurn) []api.ChatMessage {
	messages := make([]api.ChatMessage, 0, 2*len(turns))
	for _, turn := range turns {
		prompt := api.ChatMessage{Role: api.ChatMessageRoleUser, Content: turn.Prompt, Metadata: &api.ChatMessageMetadata{Step: ptrOf(turn.Step)}}
		if turn.Sender != "" {
			prompt.Metadata.SentBy = ptrOf(turn.Sender)
		}
		messages = append(messages, prompt, api.ChatMessage{
			Role: api.ChatMessageRoleAssistant, Content: turn.Reply, Metadata: &api.ChatMessageMetadata{Step: ptrOf(turn.Step)},
		})
	}
	return messages
}
