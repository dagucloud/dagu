// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The ID of a new claude conversation depends only on its root DAG-run and
// its name, so every turn on every host derives the same one, and no two
// root DAG-runs or names share one.
func TestConversationNewID(t *testing.T) {
	t.Parallel()
	newID := registry["claude"].Conversation.NewID
	root := ir.NewDAGRunRef("review", "019b3c6e-0000-7000-8000-000000000001")
	id := newID(root, "main")
	parsed, err := uuid.Parse(id)
	require.NoError(t, err)
	assert.Equal(t, parsed.String(), id)
	assert.Equal(t, id, newID(root, "main"))

	others := []string{
		newID(root, "other"),
		newID(ir.NewDAGRunRef("review", "019b3c6e-0000-7000-8000-000000000002"), "main"),
		newID(ir.NewDAGRunRef("deploy", root.ID), "main"),
		// The fields do not run into each other.
		newID(ir.NewDAGRunRef("review", root.ID+"main"), ""),
	}
	for _, other := range others {
		assert.NotEqual(t, id, other)
	}
}

// A refused key or long option names itself. Dagu cannot tell what a
// short option in args names, so its error asks for the long form.
func TestConversationOptionConflict(t *testing.T) {
	t.Parallel()
	const what = "can select, fork, or turn off a session of the CLI, or move it to another working directory, which a conversation step decides"
	assert.EqualError(t, ConversationOptionConflict("session_id"), `option_conflict: option "session_id" `+what)
	assert.EqualError(t, ConversationArgConflict("--resume"), `option_conflict: option "--resume" `+what)
	assert.EqualError(t, ConversationArgConflict("-r"), `option_conflict: Dagu cannot tell whether the short option "-r" `+what+"; pass its long form in args")
}
