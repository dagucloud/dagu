// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func askingNode(interaction ir.AgentInteraction) *ir.Node {
	interaction.ID, interaction.Status = "ask-1", ir.AgentInteractionPending
	return &ir.Node{Step: ir.Step{Name: "ask"}, Status: ir.NodeWaiting, AgentSession: &ir.AgentSession{
		Provider: "opencode", Generation: 1, State: ir.AgentSessionWaiting, Interactions: []ir.AgentInteraction{interaction},
	}}
}

func answerAgent(t *testing.T, node *ir.Node, answer dagrun.AgentAnswer, by string) error {
	t.Helper()
	cmd, err := dagrun.NewAnswerCommand(dagrun.Target{Step: node.Step.Name}, answer, by, time.Now())
	require.NoError(t, err)
	_, err = cmd.Decide(&ir.DAGRunStatus{Nodes: []*ir.Node{node}})
	return err
}

// An answer that fits its question readies the step once. Any other changes nothing,
// and its refusal, which may be logged, does not repeat it.
func TestAnswerAgent(t *testing.T) {
	t.Parallel()
	questions := ir.AgentInteraction{Kind: ir.AgentInteractionQuestion, Questions: []ir.AgentQuestion{
		{Multiple: true, Custom: true, Options: []ir.AgentQuestionOption{{Label: "A"}}},
		{Options: []ir.AgentQuestionOption{{Label: "Only"}}},
	}}
	permission := ir.AgentInteraction{Kind: ir.AgentInteractionPermission, Permission: "edit"}
	scoped, write := permission, permission
	scoped.AllowForSessionPatterns = []string{"git status *"}
	write.Permission = ir.AgentPermissionBrowserWrite
	for name, tc := range map[string]struct {
		interaction ir.AgentInteraction
		answer      dagrun.AgentAnswer
		want        ir.AgentInteractionStatus // Empty when refused.
	}{
		"Answers":          {questions, dagrun.AgentAnswer{Answers: [][]string{{" A ", "custom"}, {"Only"}}}, ir.AgentInteractionAnswered},
		"RejectedQuestion": {questions, dagrun.AgentAnswer{Decision: "reject"}, ir.AgentInteractionRejected},
		"NotOffered":       {questions, dagrun.AgentAnswer{Answers: [][]string{{"A"}, {"s3cret"}}}, ""},
		"MissingAnswer":    {questions, dagrun.AgentAnswer{Answers: [][]string{{"A"}}}, ""},
		"EmptyAnswer":      {questions, dagrun.AgentAnswer{Answers: [][]string{{" "}, {"Only"}}}, ""},
		"Once":             {permission, dagrun.AgentAnswer{Decision: "once"}, ir.AgentInteractionAnswered},
		"Session":          {scoped, dagrun.AgentAnswer{Decision: "session"}, ir.AgentInteractionAnswered},
		"SessionUnscoped":  {permission, dagrun.AgentAnswer{Decision: "session"}, ""},
		"SkipWrite":        {write, dagrun.AgentAnswer{Decision: "skip"}, ir.AgentInteractionAnswered},
		"SkipOther":        {permission, dagrun.AgentAnswer{Decision: "skip"}, ""},
		"RejectPermission": {permission, dagrun.AgentAnswer{Decision: "reject"}, ir.AgentInteractionRejected},
		"NoDecision":       {permission, dagrun.AgentAnswer{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := askingNode(tc.interaction)
			before := ir.CloneAgentSession(node.AgentSession)
			tc.answer.InteractionID, tc.answer.ActorID = "ask-1", "user-1"

			err := answerAgent(t, node, tc.answer, "alice")

			if tc.want == "" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "s3cret")
				require.Equal(t, ir.NodeWaiting, node.Status)
				require.Equal(t, before, ir.CloneAgentSession(node.AgentSession))
				return
			}
			require.NoError(t, err)
			require.Equal(t, ir.NodeNotStarted, node.Status)
			answered := node.AgentSession.Interactions[0]
			require.Equal(t, tc.want, answered.Status)
			require.Equal(t, tc.answer.Decision, answered.Decision)
			require.Equal(t, []string{"alice", "user-1"}, []string{answered.RespondedBy, answered.RespondedByID})
			if name == "Answers" {
				require.Equal(t, [][]string{{"A", "custom"}, {"Only"}}, answered.Answers)
			}
			require.Error(t, answerAgent(t, node, tc.answer, "bob"), "a second answer")
		})
	}

	unknown := dagrun.AgentAnswer{InteractionID: "ask-2", Decision: "once"}
	require.ErrorIs(t, answerAgent(t, askingNode(permission), unknown, "alice"), dagrun.ErrInteractionNotFound)
}

// A restart starts over in a new generation, whether the step waits or has ended.
func TestRestartAgentSession(t *testing.T) {
	t.Parallel()
	for _, status := range []ir.NodeStatus{ir.NodeWaiting, ir.NodeSucceeded} {
		node := &ir.Node{
			Status: status, Error: "unconfirmed action", Unsettled: true,
			ChatMessages: []ir.LLMMessage{{Role: ir.LLMRoleAssistant, Content: "old"}},
			AgentSession: &ir.AgentSession{
				Provider: "browser", SessionID: "session-old", Generation: 2, OwnerWorkerID: "worker-a",
				State: ir.AgentSessionUnavailable, PromptSent: true, SessionOwned: true, PromptMessageID: "message-old",
				Usage: ir.AgentUsage{TotalTokens: 100}, Interactions: []ir.AgentInteraction{{ID: "old"}},
				PermissionGrants: []ir.AgentPermissionGrant{{Permission: "bash", Patterns: []string{"git *"}}},
			},
		}

		require.NoError(t, dagrun.RestartAgentSession(node, time.Now()))

		assert.Equal(t, ir.NodeNotStarted, node.Status)
		assert.Empty(t, node.Error)
		assert.False(t, node.Unsettled)
		assert.Empty(t, node.ChatMessages)
		session := node.AgentSession
		require.Len(t, session.Events, 1)
		assert.Equal(t, "Starting a clean browser session", session.Events[0].Content)
		session.Events = nil
		assert.Equal(t, &ir.AgentSession{
			Provider: "browser", Generation: 3, State: ir.AgentSessionStarting, RestartPending: true,
			DiscardedSessionID: "session-old", DiscardedOwned: true,
		}, session)
	}

	require.Error(t, dagrun.RestartAgentSession(&ir.Node{Status: ir.NodeRunning, AgentSession: &ir.AgentSession{}}, time.Now()))
	require.Error(t, dagrun.RestartAgentSession(&ir.Node{Status: ir.NodeWaiting}, time.Now()))
}

// A session keeps only its latest events, whose numbers go on.
func TestAgentEventsCapped(t *testing.T) {
	t.Parallel()
	node := &ir.Node{Status: ir.NodeWaiting, AgentSession: &ir.AgentSession{Provider: "opencode"}}
	for range 1001 {
		node.Status = ir.NodeWaiting
		require.NoError(t, dagrun.RestartAgentSession(node, time.Now()))
	}
	events := node.AgentSession.Events
	require.Len(t, events, 1000)
	assert.EqualValues(t, 2, events[0].Sequence)
	assert.EqualValues(t, 1001, events[999].Sequence)
}
