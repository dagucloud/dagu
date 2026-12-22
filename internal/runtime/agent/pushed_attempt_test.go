// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
)

// The messages of a chat or ask_user step go to the coordinator once after
// each change: a push that the coordinator did not accept sends them again,
// and an accepted one does not. The messages of the retried run count as
// sent, and those of a step that holds no conversation stay with its status
// records.
func TestPushedAttemptSendsChatMessagesOnce(t *testing.T) {
	t.Parallel()

	for name, plan := range map[string]ir.Step{
		"chat":     {Name: "plan", Chat: true},
		"ask_user": {Name: "plan", AskUser: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			earlier := []ir.LLMMessage{{Role: ir.LLMRoleUser, Content: "Propose a plan."}}
			retried := &ir.DAGRunStatus{Nodes: []*ir.Node{{Step: plan, ChatMessages: earlier}}}
			attempt := newPushedAttempt(runstate.NewNoopAttempt(runstate.BeginAttemptRequest{}), retried)
			status := ir.DAGRunStatus{Nodes: []*ir.Node{
				{Step: plan},
				{Step: ir.Step{Name: "summary"}},
			}}
			messagesOf := func(status ir.DAGRunStatus) []ir.LLMMessage { return status.Nodes[0].ChatMessages }

			pushed, sent := attempt.withChatMessages(status)
			assert.Empty(t, messagesOf(pushed), "the retried run's messages are with the coordinator")
			assert.Empty(t, sent)

			turn := append(slices.Clone(earlier), ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Plan A."})
			require.NoError(t, attempt.WriteStepMessages(t.Context(), "plan", turn))
			require.NoError(t, attempt.WriteStepMessages(t.Context(), "summary", turn))
			pushed, _ = attempt.withChatMessages(status)
			assert.Equal(t, turn, messagesOf(pushed))
			assert.Empty(t, pushed.Nodes[1].ChatMessages)
			assert.Empty(t, messagesOf(status), "the caller's status stays as it was")

			pushed, sent = attempt.withChatMessages(status)
			assert.Equal(t, turn, messagesOf(pushed), "a push that was not accepted sends them again")
			attempt.markPushed(sent)
			pushed, _ = attempt.withChatMessages(status)
			assert.Empty(t, messagesOf(pushed))
		})
	}
}
