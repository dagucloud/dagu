// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// dag.enqueue stores its child as a DAG-run of its own, which the parent
// lists in SubRuns. The sub DAG-run endpoints reach the child's chat step
// through the parent, which has finished.
func TestEndSubDAGRunStepChatHandlesTopLevelDagEnqueueRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	parent := &ir.DAG{
		Name:  "dag_enqueue_chat_parent",
		Steps: []ir.Step{{Name: "enqueue-child"}},
	}
	child := &ir.DAG{
		Name: "dag_enqueue_chat_child",
		Steps: []ir.Step{{
			Name:     "plan",
			Chat:     true,
			Approval: &ir.ApprovalConfig{Prompt: "Proceed?"},
		}},
	}
	parentRunID := "chat-parent-run"
	childRunID := "chat-child-run"
	seedLatestDAGRunStatus(t, server, parent, parentRunID, ir.Succeeded, seedDAGRunStatusOptions{
		subRuns: map[string][]ir.SubDAGRun{
			"enqueue-child": {{DAGRunID: childRunID, DAGName: child.Name}},
		},
	})
	seedLatestDAGRunStatus(t, server, child, childRunID, ir.Waiting, seedDAGRunStatusOptions{
		nodeStatuses: map[string]ir.NodeStatus{"plan": ir.NodeWaiting},
	})

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/plan/end-chat", parent.Name, parentRunID, childRunID),
		nil,
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.ChatStepActionResponse
	resp.Unmarshal(t, &body)
	require.Equal(t, childRunID, body.DagRunId)
	// The step's approval gate opens once its chat ends: nothing resumes.
	require.False(t, body.Resumed)

	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(child.Name, childRunID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	require.Equal(t, ir.NodeWaiting, status.Nodes[0].Status)
	require.True(t, status.Nodes[0].Chat.Ended())
}
