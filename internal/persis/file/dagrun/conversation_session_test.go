// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testBinding = dagrun.SessionBinding{Provider: "agent", Target: "agent acp", WorkDir: "/work", Owner: "server"}

// markPrompted marks the prompt of the turn turnID in the session session-ref.
func markPrompted(conv dagrun.SessionConversation, turnID string) error {
	return conv.MarkPrompted(context.Background(), turnID, "session-ref", testBinding, dagrun.PromptMark{PushBack: 1})
}

func sessionConversation(t *testing.T) dagrun.SessionConversation {
	t.Helper()
	_, conv := setupConversation(t, 1<<20)
	session, ok := conv.(dagrun.SessionConversation)
	require.True(t, ok)
	return session
}

// The mark outlives a release and a crash, and only a kept turn that ended
// clears it.
func TestConversationMarkPrompted(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, markPrompted(conv, head.Active.ID))
	require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID))

	after, err := conv.Head(ctx)
	require.NoError(t, err)
	require.NotNil(t, after.Session)
	require.Len(t, after.Session.Prompts, 1)
	assert.Equal(t, "session-ref", after.Session.Ref)
	assert.Equal(t, dagrun.PromptMark{Step: "chat", PushBack: 1}, after.Session.Prompts[0])

	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NotNil(t, head.Session)
	assert.Len(t, head.Session.Prompts, 1)
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Turn: dagrun.ConversationTurn{Prompt: "p", Reply: "r"}})
	require.NoError(t, err)
	require.NotNil(t, kept.Session)
	assert.Empty(t, kept.Session.Prompts)
	assert.Equal(t, "session-ref", kept.Session.Ref)
	assert.Equal(t, head.Active.ID, kept.LastTurnID)
}

// A failed turn is kept for the person to read, and the mark stays.
func TestConversationKeepUncertain(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, markPrompted(conv, head.Active.ID))
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Uncertain: true, Turn: dagrun.ConversationTurn{Prompt: "p"}})
	require.NoError(t, err)
	assert.Equal(t, 1, kept.Turns)
	require.NotNil(t, kept.Session)
	assert.Len(t, kept.Session.Prompts, 1)

	// A lost answer is repeated without keeping the turn twice.
	again, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Uncertain: true})
	require.NoError(t, err)
	assert.Equal(t, 1, again.Turns)
}

func TestConversationMarkPromptedInactive(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	require.ErrorIs(t, markPrompted(conv, "nope"), dagrun.ErrTurnNotActive)
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.ErrorIs(t, markPrompted(conv, "other"), dagrun.ErrTurnNotActive)
	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.Nil(t, after.Session)
	assert.Equal(t, head.Active.ID, after.Active.ID)
}

func TestSessionBindingDiffers(t *testing.T) {
	binding := testBinding
	assert.Empty(t, binding.Differs(binding))
	other := binding
	other.WorkDir, other.Owner = "/else", "worker-1"
	assert.Equal(t, []string{"working directory", "owner"}, binding.Differs(other))
}

// A turn that writes files is a turn of a CLI, which never keeps a turn on
// the head of an agent with its own session: it would clear the mark of a
// prompt that it never acknowledged. The store refuses it, whichever host
// the turn runs on, and an agent that keeps its own session never marks a
// head that holds files.
func TestConversationRefusesOtherKindOfAgent(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, markPrompted(conv, head.Active.ID))
	require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID))

	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "cli"})
	require.NoError(t, err)
	_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: head.Active.ID,
		Files:  []dagrun.ConversationFileUpdate{{Name: "session.jsonl", Data: strings.NewReader("x")}},
		Turn:   dagrun.ConversationTurn{Prompt: "p", Reply: "r"},
	})
	require.ErrorIs(t, err, dagrun.ErrConversationAgentKind)
	after, err := conv.Head(ctx)
	require.NoError(t, err)
	require.NotNil(t, after.Session)
	assert.Len(t, after.Session.Prompts, 1)
	assert.Equal(t, 0, after.Turns)
	require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID))

	_, files := setupConversation(t, 1<<20)
	fileHead, err := files.StartTurn(ctx, dagrun.StartTurnRequest{Step: "cli"})
	require.NoError(t, err)
	_, err = files.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: fileHead.Active.ID,
		Files:  []dagrun.ConversationFileUpdate{{Name: "session.jsonl", Data: strings.NewReader("x")}},
	})
	require.NoError(t, err)
	next, err := files.StartTurn(ctx, dagrun.StartTurnRequest{Step: "acp"})
	require.NoError(t, err)
	err = markPrompted(files.(dagrun.SessionConversation), next.Active.ID)
	require.ErrorIs(t, err, dagrun.ErrConversationAgentKind)
}

func TestConversationTurnReceiptLifecycle(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)
	runA := ir.NewDAGRunRef("dag", "run-a")
	runB := ir.NewDAGRunRef("dag", "run-b")

	// KeepTurn records a receipt scoped to the step, message, push-back, and turn.
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: runA, Step: "plan"})
	require.NoError(t, err)
	turnOne := head.Active.ID
	require.NoError(t, conv.MarkPrompted(ctx, turnOne, "session-ref", testBinding, dagrun.PromptMark{
		MessageID: "msg-1",
		PushBack:  2,
	}))
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: turnOne,
		Turn:   dagrun.ConversationTurn{Prompt: "p1", Reply: "r1", Succeeded: true},
	})
	require.NoError(t, err)
	require.NotNil(t, kept.Session)
	assert.Empty(t, kept.Session.Prompts)
	receipt := kept.Session.Receipt(runA, "plan")
	require.NotNil(t, receipt)
	assert.Equal(t, dagrun.TurnReceipt{
		DAGRun:    runA,
		Step:      "plan",
		MessageID: "msg-1",
		PushBack:  2,
		TurnID:    turnOne,
	}, *receipt)

	// Another step or DAG run keeping/settling a turn advances LastTurnID
	// without clearing or overwriting plan's receipt.
	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: runB, Step: "implement"})
	require.NoError(t, err)
	turnTwo := head.Active.ID
	require.NoError(t, conv.MarkPrompted(ctx, turnTwo, "session-ref", testBinding, dagrun.PromptMark{}))
	kept, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: turnTwo,
		Turn:   dagrun.ConversationTurn{Prompt: "p2", Reply: "r2", Succeeded: true},
	})
	require.NoError(t, err)
	assert.Equal(t, turnTwo, kept.LastTurnID)
	require.NotNil(t, kept.Session.Receipt(runA, "plan"))
	require.NotNil(t, kept.Session.Receipt(runB, "implement"))

	// Uncertain turns never create a completion receipt.
	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: runB, Step: "review"})
	require.NoError(t, err)
	require.NoError(t, conv.MarkPrompted(ctx, head.Active.ID, "session-ref", testBinding, dagrun.PromptMark{}))
	kept, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID:    head.Active.ID,
		Uncertain: true,
		Turn:      dagrun.ConversationTurn{Prompt: "p3"},
	})
	require.NoError(t, err)
	assert.Nil(t, kept.Session.Receipt(runB, "review"))
	assert.NotNil(t, kept.Session.Prompt(runB, "review"))

	// AckTurnReceipt clears only the matching receipt.
	require.NoError(t, conv.AckTurnReceipt(ctx, runA, "plan", "wrong-turn"))
	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.NotNil(t, after.Session.Receipt(runA, "plan"))

	require.NoError(t, conv.AckTurnReceipt(ctx, runA, "plan", turnOne))
	after, err = conv.Head(ctx)
	require.NoError(t, err)
	assert.Nil(t, after.Session.Receipt(runA, "plan"))
	assert.NotNil(t, after.Session.Receipt(runB, "implement"))

	// MarkPrompted for a later turn supersedes an unsettled receipt of the same step.
	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: runB, Step: "implement"})
	require.NoError(t, err)
	require.NoError(t, conv.MarkPrompted(ctx, head.Active.ID, "session-ref", testBinding, dagrun.PromptMark{MessageID: "msg-2"}))
	after, err = conv.Head(ctx)
	require.NoError(t, err)
	assert.Nil(t, after.Session.Receipt(runB, "implement"))
	require.NotNil(t, after.Session.Prompt(runB, "implement"))
}

func TestConversationAckTurnReceiptClearedCheck(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, conv := setupConversation(t, 1<<20)
	_ = store
	sessConv := conv.(*conversation)
	runA := ir.NewDAGRunRef("dag-a", "run-1")

	head, err := sessConv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: runA, Step: "plan"})
	require.NoError(t, err)
	turnID := head.Active.ID
	require.NoError(t, sessConv.MarkPrompted(ctx, turnID, "session-ref", testBinding, dagrun.PromptMark{}))
	_, err = sessConv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: turnID,
		Turn:   dagrun.ConversationTurn{Reply: "ok", Succeeded: true},
	})
	require.NoError(t, err)

	// Receipt stays on disk when a failed head write does not land, even though
	// Turns and Active did not change (unlike headLanded).
	cleared, err := sessConv.receiptCleared(runA, "plan", turnID)
	require.NoError(t, err)
	assert.False(t, cleared)

	require.NoError(t, sessConv.AckTurnReceipt(ctx, runA, "plan", turnID))
	cleared, err = sessConv.receiptCleared(runA, "plan", turnID)
	require.NoError(t, err)
	assert.True(t, cleared)
}
