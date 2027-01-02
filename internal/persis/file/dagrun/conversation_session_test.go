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

// keepPrompted runs a turn of step in dagRun that sends the prompt of mark, and
// keeps it with receipt.
func keepPrompted(t *testing.T, conv dagrun.SessionConversation, dagRun ir.DAGRunRef, step string, mark dagrun.PromptMark, uncertain bool, receipt dagrun.TurnReceipt) (string, dagrun.ConversationSession) {
	t.Helper()
	head, err := conv.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: dagRun, Step: step})
	require.NoError(t, err)
	turnID := head.Active.ID
	require.NoError(t, conv.MarkPrompted(t.Context(), turnID, "session-ref", testBinding, mark))
	kept, err := conv.KeepTurn(t.Context(), dagrun.KeepTurnRequest{TurnID: turnID, Uncertain: uncertain, Receipt: receipt})
	require.NoError(t, err)
	return turnID, *kept.Session
}

// A kept turn leaves a receipt in place of its mark, until it is acknowledged or
// its step sends another prompt. A turn of another step changes neither.
func TestConversationTurnReceipt(t *testing.T) {
	conv := sessionConversation(t)
	runA, runB := ir.NewDAGRunRef("dag", "run-a"), ir.NewDAGRunRef("dag", "run-b")
	session := func() dagrun.ConversationSession {
		head, err := conv.Head(t.Context())
		require.NoError(t, err)
		return *head.Session
	}

	require.NoError(t, conv.AckTurnReceipt(t.Context(), "no such turn"))

	planned, kept := keepPrompted(t, conv, runA, "plan", dagrun.PromptMark{MessageID: "msg-1", PushBack: 2}, false,
		dagrun.TurnReceipt{Restorable: true, Outputs: "RESULT=done\n"})
	assert.Empty(t, kept.Prompts)
	want := dagrun.TurnReceipt{
		Prompt: dagrun.PromptMark{DAGRun: runA, Step: "plan", MessageID: "msg-1", PushBack: 2},
		TurnID: planned, Restorable: true, Outputs: "RESULT=done\n",
	}
	assert.Equal(t, []dagrun.TurnReceipt{want}, kept.Receipts)
	assert.Equal(t, kept.Receipts, session().Receipts, "the receipt is stored")

	_, _ = keepPrompted(t, conv, runA, "implement", dagrun.PromptMark{}, false, dagrun.TurnReceipt{})
	_, kept = keepPrompted(t, conv, runB, "plan", dagrun.PromptMark{}, false, dagrun.TurnReceipt{})
	assert.Equal(t, &want, kept.Receipt(runA, "plan"))
	assert.NotNil(t, kept.Receipt(runA, "implement"))
	assert.NotNil(t, kept.Receipt(runB, "plan"))

	require.NoError(t, conv.AckTurnReceipt(t.Context(), planned))
	assert.Nil(t, session().Receipt(runA, "plan"))
	assert.Len(t, session().Receipts, 2)

	_, kept = keepPrompted(t, conv, runB, "plan", dagrun.PromptMark{MessageID: "msg-2"}, true, dagrun.TurnReceipt{Restorable: true})
	assert.Nil(t, kept.Receipt(runB, "plan"), "an uncertain turn leaves no receipt")
	assert.NotNil(t, kept.Prompt(runB, "plan"))
}
