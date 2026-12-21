// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// errNoConversations reports a conversation of a repository that keeps
// none.
var errNoConversations = errors.New("this DAG-run store keeps no agent conversations")

// Conversations returns the store of the agent conversations of the
// repository's root runs. A conversation is kept with the run that holds
// its root, in the history or among the ephemeral runs.
func (r *DAGRunRepository) Conversations() dagrun.ConversationStore {
	return repositoryConversations{repo: r}
}

// repositoryConversations opens each conversation in the store of the run
// that holds its root.
type repositoryConversations struct {
	repo *DAGRunRepository
}

func (c repositoryConversations) Open(ctx context.Context, root ir.DAGRunRef, name string) (dagrun.Conversation, error) {
	store := c.repo.conversations
	if _, ephemeral := c.repo.storeHolding(ctx, root); ephemeral {
		store = c.repo.ephemeralConvs
	}
	if store == nil {
		return nil, errNoConversations
	}
	return store.Open(ctx, root, name)
}

// Of finds the run from the attempt's own directory, which the history and
// the ephemeral runs alike hold, so either store opens it.
func (c repositoryConversations) Of(attemptDir string) (dagrun.RunConversations, error) {
	if c.repo.conversations == nil {
		return nil, errNoConversations
	}
	return c.repo.conversations.Of(attemptDir)
}
