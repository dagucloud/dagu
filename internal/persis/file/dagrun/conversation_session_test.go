// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testSession() dagrun.ConversationSession {
	return dagrun.ConversationSession{
		Ref:     "session-ref",
		Binding: dagrun.SessionBinding{Provider: "agent", Target: "agent acp", WorkDir: "/work", Owner: "server"},
	}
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
	require.NoError(t, conv.MarkPrompted(ctx, head.Active.ID, testSession()))
	require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID))

	after, err := conv.Head(ctx)
	require.NoError(t, err)
	require.NotNil(t, after.Session)
	assert.True(t, after.Session.Prompted)
	assert.Equal(t, "session-ref", after.Session.Ref)

	head, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NotNil(t, head.Session)
	assert.True(t, head.Session.Prompted)
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Turn: dagrun.ConversationTurn{Prompt: "p", Reply: "r"}})
	require.NoError(t, err)
	require.NotNil(t, kept.Session)
	assert.False(t, kept.Session.Prompted)
	assert.Equal(t, "session-ref", kept.Session.Ref)
	assert.Equal(t, head.Active.ID, kept.LastTurnID)
}

// A failed turn is kept for the person to read, and the mark stays.
func TestConversationKeepUncertain(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, conv.MarkPrompted(ctx, head.Active.ID, testSession()))
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Uncertain: true, Turn: dagrun.ConversationTurn{Prompt: "p"}})
	require.NoError(t, err)
	assert.Equal(t, 1, kept.Turns)
	require.NotNil(t, kept.Session)
	assert.True(t, kept.Session.Prompted)

	// A lost answer is repeated without keeping the turn twice.
	again, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Uncertain: true})
	require.NoError(t, err)
	assert.Equal(t, 1, again.Turns)
}

func TestConversationMarkPromptedInactive(t *testing.T) {
	ctx := context.Background()
	conv := sessionConversation(t)

	require.ErrorIs(t, conv.MarkPrompted(ctx, "nope", testSession()), dagrun.ErrTurnNotActive)
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.ErrorIs(t, conv.MarkPrompted(ctx, "other", testSession()), dagrun.ErrTurnNotActive)
	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.Nil(t, after.Session)
	assert.Equal(t, head.Active.ID, after.Active.ID)
}

func TestSessionBindingDiffers(t *testing.T) {
	binding := testSession().Binding
	assert.Empty(t, binding.Differs(binding))
	other := binding
	other.WorkDir, other.Sandbox = "/else", "box"
	assert.Equal(t, []string{"working directory", "sandbox"}, binding.Differs(other))
}
