// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

// The messages of a step that names a conversation leave out the turns of
// a DAG-run in a workspace the caller cannot see.
func TestStepChatMessagesVisibility(t *testing.T) {
	t.Parallel()
	store := filedagrun.NewStore(t.TempDir())
	repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{
		Conversations: filedagrun.NewConversationStore(store, 1<<20),
	})
	rootRef, childRef := ir.NewDAGRunRef("deploy", "run-1"), ir.NewDAGRunRef("review", "run-2")
	// run records a DAG-run of workspace whose step implement names the
	// conversation main and keeps one turn of it.
	run := func(ref, root ir.DAGRunRef, workspace, prompt string) (*ir.DAGRunStatus, dagrun.Attempt) {
		step := ir.Step{Name: "implement", Conversation: "main", ExecutorConfig: ir.ExecutorConfig{Type: "harness"}}
		attempt, err := repository.CreateAttempt(t.Context(), &ir.DAG{Name: ref.Name, Steps: []ir.Step{step}}, time.Now(), ref.ID,
			persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
		require.NoError(t, err)
		status := &ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: root,
			Status: ir.Succeeded, Labels: []string{"workspace=" + workspace}, Nodes: []*ir.Node{{Step: step}}}
		require.NoError(t, attempt.Open(t.Context()))
		require.NoError(t, attempt.Write(t.Context(), *status))
		require.NoError(t, attempt.Close(t.Context()))

		conversation, err := repository.Conversations().Open(t.Context(), rootRef, "main")
		require.NoError(t, err)
		head, err := conversation.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: ref, AttemptID: attempt.ID(), Step: step.Name})
		require.NoError(t, err)
		_, err = conversation.KeepTurn(t.Context(), dagrun.KeepTurnRequest{
			TurnID: head.Active.ID,
			Files:  []dagrun.ConversationFileUpdate{{Name: "session.jsonl", Data: strings.NewReader(prompt)}},
			Turn:   dagrun.ConversationTurn{Prompt: prompt, Reply: "Done."},
		})
		require.NoError(t, err)
		return status, attempt
	}
	root, rootAttempt := run(rootRef, ir.DAGRunRef{}, "ops", "Implement it.")
	run(childRef, rootRef, "secret", "Review the keys.")
	a := &API{dagRunRepository: repository}
	ctx := auth.WithUser(context.Background(), &auth.User{
		ID: "cloud:user-1", Role: auth.RoleViewer, AuthProvider: auth.AuthProviderCloud,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleViewer}}},
	})
	prompts := func(ctx context.Context) []string {
		messages, err := a.stepChatMessages(ctx, root, root.Nodes[0], rootAttempt)
		require.NoError(t, err)
		var prompts []string
		for _, message := range messages {
			if message.Role == "user" {
				prompts = append(prompts, message.Content)
			}
		}
		return prompts
	}

	require.Equal(t, []string{"Implement it."}, prompts(ctx))
	require.Equal(t, []string{"Implement it.", "Review the keys."}, prompts(context.Background()))
}
