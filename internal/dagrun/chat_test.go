// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitingChatNode(approval *ir.ApprovalConfig) *ir.Node {
	return &ir.Node{
		Step:              ir.Step{Name: "plan", Chat: true, Approval: approval},
		Status:            ir.NodeWaiting,
		Stdout:            "/logs/plan.out",
		ApprovalIteration: 1,
		ModelUsage:        &ir.StepModelUsage{Models: []ir.ModelUsage{{Provider: "openai", Model: "gpt-4o"}}},
	}
}

// A message readies the step for the turn that answers it, keeping what the
// step spent and its push-back state.
func TestSendChatMessage(t *testing.T) {
	t.Parallel()

	node := waitingChatNode(nil)
	message := ir.ChatMessage{Content: "Use the second option.", By: "alice", ByID: "u-1"}
	require.NoError(t, dagrun.SendChatMessage(node, message))

	assert.Equal(t, ir.NodeNotStarted, node.Status)
	assert.Equal(t, &message, node.Chat.PendingMessage())
	assert.Equal(t, 1, node.ApprovalIteration)
	assert.NotNil(t, node.ModelUsage)
	assert.False(t, dagrun.ChatWaiting(node))

	// The step does not wait while its turn is pending.
	require.ErrorIs(t, dagrun.SendChatMessage(node, message), dagrun.ErrChatNotWaiting)
}

func TestSendChatMessageRefused(t *testing.T) {
	t.Parallel()

	running := waitingChatNode(nil)
	running.Status = ir.NodeRunning
	held := waitingChatNode(nil)
	held.Status = ir.NodeOnHold
	ended := waitingChatNode(nil)
	require.NoError(t, dagrun.EndChat(ended, "alice", "u-1", time.Now()))
	gate := waitingChatNode(&ir.ApprovalConfig{})
	gate.Step.Chat = false

	for _, tc := range []struct {
		name    string
		node    *ir.Node
		content string
		want    error
	}{
		{"during a turn", running, "hi", dagrun.ErrChatNotWaiting},
		{"on hold", held, "hi", dagrun.ErrChatNotWaiting},
		{"after the chat ended", ended, "hi", dagrun.ErrChatNotWaiting},
		{"not a chat step", gate, "hi", dagrun.ErrNotChatStep},
		{"empty", waitingChatNode(nil), " \n", dagrun.ErrInvalidChatMessage},
		{"too large", waitingChatNode(nil), strings.Repeat("x", dagrun.MaxChatMessageSize+1), dagrun.ErrInvalidChatMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := dagrun.SendChatMessage(tc.node, ir.ChatMessage{Content: tc.content})
			require.ErrorIs(t, err, tc.want)
		})
	}
}

// A message to an ended chat whose approval gate waits opens the chat again:
// the next turn answers it, and the gate opens when the chat ends once more.
func TestSendChatMessageAtGate(t *testing.T) {
	t.Parallel()

	node := waitingChatNode(&ir.ApprovalConfig{})
	require.NoError(t, dagrun.EndChat(node, "alice", "u-1", time.Now()))
	message := ir.ChatMessage{Content: "One more change."}
	require.NoError(t, dagrun.SendChatMessage(node, message))

	assert.Equal(t, ir.NodeNotStarted, node.Status)
	assert.Equal(t, &message, node.Chat.PendingMessage())
	assert.False(t, node.Chat.Ended())
	// The reply that the chat ended with stays its result.
	assert.Equal(t, &ir.ChatReply{Stdout: "/logs/plan.out"}, node.Chat.Reply)
}

// Ending the chat succeeds the step, or opens its approval gate.
func TestEndChat(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	node := waitingChatNode(nil)
	require.NoError(t, dagrun.EndChat(node, "alice", "u-1", at))
	assert.Equal(t, ir.NodeSucceeded, node.Status)
	assert.True(t, node.Chat.Ended())
	assert.Equal(t, "alice", node.Chat.EndedBy)
	assert.Equal(t, "u-1", node.Chat.EndedByID)
	require.ErrorIs(t, dagrun.EndChat(node, "alice", "u-1", at), dagrun.ErrChatNotWaiting)

	gated := waitingChatNode(&ir.ApprovalConfig{})
	require.NoError(t, dagrun.EndChat(gated, "alice", "u-1", at))
	assert.Equal(t, ir.NodeWaiting, gated.Status)
	assert.False(t, dagrun.ChatWaiting(gated))
}

// An ask_user step that waits on its question takes an answer and an end,
// as a chat step does. One whose agent ended the conversation and that
// waits for its approval takes no other end.
func TestAskUserStepActions(t *testing.T) {
	t.Parallel()

	asking := waitingChatNode(&ir.ApprovalConfig{})
	asking.Step.Chat, asking.Step.AskUser = false, true
	require.True(t, dagrun.ChatWaiting(asking))
	require.NoError(t, dagrun.SendChatMessage(asking, ir.ChatMessage{Content: "Postgres."}))

	ended := waitingChatNode(&ir.ApprovalConfig{})
	ended.Step.Chat, ended.Step.AskUser = false, true
	ended.Chat = &ir.NodeChat{EndedAt: "2026-12-20T09:00:00Z"}
	assert.False(t, dagrun.ChatWaiting(ended))
	require.ErrorIs(t, dagrun.EndChat(ended, "alice", "u-1", time.Now()), dagrun.ErrChatNotWaiting)
}

// A chat that has no successful reply cannot end, and the outputs of the
// last successful turn stay through a message.
func TestEndChatUnreplied(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	node := waitingChatNode(nil)
	node.Chat = &ir.NodeChat{}
	require.ErrorIs(t, dagrun.EndChat(node, "alice", "u-1", at), dagrun.ErrChatNotWaiting)
	assert.Equal(t, ir.NodeWaiting, node.Status)

	// A message keeps the state, and a reply lets the chat end.
	require.NoError(t, dagrun.SendChatMessage(node, ir.ChatMessage{Content: "again"}))
	assert.Nil(t, node.Chat.Reply)

	replied := waitingChatNode(nil)
	out := "answer"
	replied.OutputValue = &out
	require.NoError(t, dagrun.SendChatMessage(replied, ir.ChatMessage{Content: "more"}))
	assert.Equal(t, &out, replied.OutputValue)
	assert.NotNil(t, replied.Chat.Reply)
}

// A chat that ends after a failed turn has the result of its last reply, and
// nothing of the failure.
func TestEndChatAfterFailedTurn(t *testing.T) {
	t.Parallel()

	node := waitingChatNode(nil)
	node.Stderr = "/logs/plan.err"
	for _, failed := range []string{"/logs/failed-1", "/logs/failed-2"} {
		require.NoError(t, dagrun.SendChatMessage(node, ir.ChatMessage{Content: "more"}))
		assert.Equal(t, &ir.ChatReply{Stdout: "/logs/plan.out", Stderr: "/logs/plan.err"}, node.Chat.Reply)

		node.Status, node.Stdout, node.Stderr = ir.NodeWaiting, failed+".out", failed+".err"
		node.Error, node.Unsettled = "the agent failed", true
		node.Chat.Message = nil
	}

	require.NoError(t, dagrun.EndChat(node, "alice", "u-1", time.Now()))
	assert.Equal(t, ir.NodeSucceeded, node.Status)
	assert.Equal(t, "/logs/plan.out", node.Stdout)
	assert.Equal(t, "/logs/plan.err", node.Stderr)
	assert.Empty(t, node.Error)
	assert.False(t, node.Unsettled)
}

// A message leaves every output of the last reply to the chat, and can be
// rolled back in a run whose steps have output variables.
func TestChatMessageKeepsOutputVariables(t *testing.T) {
	t.Parallel()

	original := &ir.DAGRunStatus{Nodes: []*ir.Node{{Step: ir.Step{Name: "prepare"}}, waitingChatNode(nil)}}
	for _, node := range original.Nodes {
		node.OutputVariables = &collections.SyncMap{}
		node.OutputVariables.Store("RESULT", "RESULT=earlier")
	}
	applied := cloneStatus(t, original)
	require.NoError(t, dagrun.SendChatMessage(applied.Nodes[1], ir.ChatMessage{Content: "more"}))
	assert.Equal(t, map[string]string{"RESULT": "earlier"}, applied.Nodes[1].OutputVariables.Variables())

	latest := cloneStatus(t, applied)
	require.NoError(t, dagrun.RevertPushBack(latest, original, applied))
	assert.JSONEq(t, mustJSON(t, original), mustJSON(t, latest))
}
