// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatstep

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StepMessages reads the messages of the step node of the DAG-run dagRun,
// whose attempt is attempt, as stored: masked. The messages of an agent.run
// or harness.run step that is a chat step or names a conversation are the
// kept turns of its agent conversation in conversations, of every step
// that ran one, each a user message, its prompt, and an assistant message,
// its reply; the conversation is found from attempt, with no second lookup
// of the run, and its files are never read. Those of any other step are the
// messages that attempt keeps.
func StepMessages(
	ctx context.Context,
	conversations dagrun.ConversationStore,
	dagRun ir.DAGRunRef,
	node *ir.Node,
	attempt dagrun.Attempt,
) ([]ir.LLMMessage, error) {
	if !holdsAgentConversation(node.Step) {
		return attempt.ReadStepMessages(ctx, node.Step.Name)
	}
	runConversations, err := conversations.Of(dagrun.AttemptDir(attempt))
	if err != nil {
		return nil, fmt.Errorf("open the conversations of the run: %w", err)
	}
	conversation, err := runConversations.Open(ctx, dagrun.StepConversation(dagRun, node.Step))
	if err != nil {
		return nil, fmt.Errorf("open the conversation: %w", err)
	}
	turns, err := conversation.Turns(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the conversation: %w", err)
	}
	return turnMessages(turns), nil
}

// holdsAgentConversation reports whether step continues an agent
// conversation that Dagu keeps: an agent.run or harness.run step that is a
// chat step or names a conversation. A chat.completion chat step keeps its
// messages instead.
func holdsAgentConversation(step ir.Step) bool {
	return step.Conversation != "" || step.Chat && step.ExecutorConfig.Type != ir.ExecutorTypeChat
}

// turnMessages returns each turn as a user message, its prompt from the
// person who sent it, and an assistant message, its reply.
func turnMessages(turns []dagrun.ConversationTurn) []ir.LLMMessage {
	messages := make([]ir.LLMMessage, 0, 2*len(turns))
	for _, turn := range turns {
		messages = append(messages,
			ir.LLMMessage{Role: ir.LLMRoleUser, Content: turn.Prompt, Metadata: &ir.LLMMessageMetadata{Step: turn.Step, SentBy: turn.Sender}},
			ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: turn.Reply, Metadata: &ir.LLMMessageMetadata{Step: turn.Step}},
		)
	}
	return messages
}
