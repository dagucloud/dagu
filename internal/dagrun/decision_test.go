// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decide applies a decision of user-1 to a step of status.
func decide(t *testing.T, status *ir.DAGRunStatus, step string, decision dagrun.Decision) ([]*ir.Node, error) {
	t.Helper()
	decision.ActorID = "user-1"
	cmd, err := dagrun.NewDecisionCommand(dagrun.Target{Step: step}, decision, "reviewer", time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	// The command reaches a running run through its control log.
	data, err := json.Marshal(cmd)
	require.NoError(t, err)
	var received dagrun.Command
	require.NoError(t, json.Unmarshal(data, &received))
	require.True(t, received.Settles())
	return received.Decide(status)
}

func gateStatus(approval ir.ApprovalConfig) *ir.DAGRunStatus {
	return &ir.DAGRunStatus{Status: ir.Waiting, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded, StartedAt: "2026-09-23T09:00:00Z", Stdout: "/logs/build.out"},
		{Step: ir.Step{Name: "test", Depends: []string{"build"}}, Status: ir.NodeSucceeded},
		{Step: ir.Step{Name: "gate", Depends: []string{"build"}, Approval: &approval}, Status: ir.NodeWaiting},
		{Step: ir.Step{Name: "other"}, Status: ir.NodeSucceeded},
	}}
}

func TestDecideApprove(t *testing.T) {
	t.Parallel()

	status := gateStatus(ir.ApprovalConfig{Input: []string{"TOKEN"}, Required: []string{"TOKEN"}})
	gate := status.Nodes[2]
	// The runtime step shares this map.
	shared := &collections.SyncMap{}
	shared.Store("REGION", "REGION=tokyo")
	gate.OutputVariables = shared
	gate.MaskedOutputs = &ir.MaskedOutputs{Variables: []string{"TOKEN", "REGION"}}

	_, err := decide(t, status, "gate", dagrun.Decision{Outcome: dagrun.OutcomeApproved, Inputs: map[string]string{"TOKEN": " "}})
	require.EqualError(t, err, "missing required inputs: [TOKEN]")
	require.Equal(t, ir.NodeWaiting, gate.Status)

	changed, err := decide(t, status, "gate", dagrun.Decision{Outcome: dagrun.OutcomeApproved, Inputs: map[string]string{"TOKEN": "real"}})
	require.NoError(t, err)
	assert.Equal(t, []*ir.Node{gate}, changed)
	assert.Equal(t, ir.NodeSucceeded, gate.Status)
	assert.Equal(t, "reviewer", gate.ApprovedBy)
	assert.Equal(t, "user-1", gate.ApprovedByID)
	assert.Equal(t, map[string]string{"TOKEN": "real", "REGION": "tokyo"}, gate.OutputVariables.Variables())
	assert.Equal(t, map[string]string{"REGION": "tokyo"}, shared.Variables())
	assert.Equal(t, []string{"REGION"}, gate.MaskedOutputs.Variables)
}

func TestDecideReject(t *testing.T) {
	t.Parallel()

	status := gateStatus(ir.ApprovalConfig{Required: []string{"TOKEN"}})
	reason := "not now"
	_, err := decide(t, status, "gate", dagrun.Decision{Outcome: dagrun.OutcomeRejected, Reason: &reason})
	require.NoError(t, err)
	assert.Equal(t, ir.Rejected, status.Status)
	assert.Equal(t, ir.NodeRejected, status.Nodes[2].Status)
	assert.Equal(t, reason, status.Nodes[2].RejectionReason)
	assert.Equal(t, "user-1", status.Nodes[2].RejectedByID)
}

func TestDecidePushBack(t *testing.T) {
	t.Parallel()

	status := gateStatus(ir.ApprovalConfig{Input: []string{"FEEDBACK"}, RewindTo: "build"})
	feedback := dagrun.Decision{Outcome: dagrun.OutcomePushedBack, Inputs: map[string]string{"FEEDBACK": "again", "OTHER": "dropped"}}

	// A step that would run again must not run already.
	status.Nodes[1].Status = ir.NodeRunning
	_, err := decide(t, status, "gate", feedback)
	require.EqualError(t, err, "step gate cannot be pushed back before step test ends, because that step would run again too")
	require.Equal(t, ir.NodeWaiting, status.Nodes[2].Status)

	status.Nodes[1].Status = ir.NodeSucceeded
	changed, err := decide(t, status, "gate", feedback)
	require.NoError(t, err)
	assert.Equal(t, status.Nodes[:3], changed)
	for _, node := range changed {
		assert.Equal(t, ir.NodeNotStarted, node.Status, node.Step.Name)
		assert.Equal(t, map[string]string{"FEEDBACK": "again"}, node.PushBackInputs, node.Step.Name)
		assert.Equal(t, []ir.PushBackEntry{{
			Iteration: 1, By: "reviewer", ByID: "user-1", At: "2026-09-23T10:00:00Z",
			Inputs: map[string]string{"FEEDBACK": "again"}, Step: "gate",
		}}, node.PushBackHistory, node.Step.Name)
	}
	assert.Equal(t, "/logs/build.out", status.Nodes[0].PushBackPreviousStdout)
	assert.Equal(t, ir.NodeSucceeded, status.Nodes[3].Status)
}

// A gate without declared inputs takes any feedback. No name of it may become
// an environment variable, so the feedback is in the history alone.
func TestDecidePushBackUndeclared(t *testing.T) {
	t.Parallel()

	status := gateStatus(ir.ApprovalConfig{RewindTo: "build"})
	feedback := map[string]string{"NOTE": "shorter"}
	changed, err := decide(t, status, "gate", dagrun.Decision{Outcome: dagrun.OutcomePushedBack, Inputs: feedback})
	require.NoError(t, err)
	require.Len(t, changed, 3)
	for _, node := range changed {
		assert.Empty(t, node.PushBackInputs, node.Step.Name)
		require.Len(t, node.PushBackHistory, 1, node.Step.Name)
		assert.Equal(t, feedback, node.PushBackHistory[0].Inputs, node.Step.Name)
	}
}

func TestDecideCompleteTask(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	outputs := `{"count":3}`
	_, err := decide(t, status, "review", dagrun.Decision{
		Outcome: dagrun.OutcomeCompleted, TaskInput: json.RawMessage(outputs), TaskOutputs: &outputs,
	})
	require.NoError(t, err)
	review := status.Nodes[3]
	assert.Equal(t, ir.NodeSucceeded, review.Status)
	assert.JSONEq(t, outputs, string(review.HumanTaskInput))
	assert.Equal(t, outputs, *review.StepOutputsValue)
	assert.Equal(t, "user-1", review.HumanTaskCompletedByID)
	assert.Equal(t, "2026-09-23T10:00:00Z", review.FinishedAt)
}

func TestDecideRefusals(t *testing.T) {
	t.Parallel()

	task := &ir.HumanTaskConfig{Prompt: "Review"}
	for _, tt := range []struct {
		name    string
		outcome dagrun.Outcome
		node    ir.Node
		inputs  map[string]string
		want    string
	}{
		{"NotWaiting", dagrun.OutcomeApproved, ir.Node{Status: ir.NodeSucceeded}, nil, "step gate is not waiting for approval (status: succeeded)"},
		{"HumanTask", dagrun.OutcomeApproved, ir.Node{Step: ir.Step{HumanTask: task}}, nil, "requires the human-task completion API"},
		{"NoHumanTask", dagrun.OutcomeCompleted, ir.Node{Step: ir.Step{Approval: &ir.ApprovalConfig{}}}, nil, "is not a human task"},
		{"NoGate", dagrun.OutcomeRejected, ir.Node{}, nil, "does not have approval configuration"},
		{"OnHold", dagrun.OutcomeRejected, ir.Node{Status: ir.NodeOnHold, Step: ir.Step{Approval: &ir.ApprovalConfig{}}}, nil, "is not waiting for approval (status: on_hold)"},
		{"Reopened", dagrun.OutcomePushedBack, ir.Node{Step: ir.Step{Approval: &ir.ApprovalConfig{}}, ApprovalIteration: 1}, nil, "step gate has changed since"},
		{"Chat", dagrun.OutcomeApproved, ir.Node{Step: ir.Step{Approval: &ir.ApprovalConfig{}, Chat: true}}, nil, "end its chat"},
		{"UndeclaredInput", dagrun.OutcomeApproved, ir.Node{Step: ir.Step{Approval: &ir.ApprovalConfig{Input: []string{"TOKEN"}}}},
			map[string]string{"TOKEN": "real", "REGION": "tokyo", "NOTE": "ok"}, "approval.input of step gate does not declare inputs: [NOTE REGION]"},
		{"UndeclaredFeedback", dagrun.OutcomePushedBack, ir.Node{Step: ir.Step{HumanTask: &ir.HumanTaskConfig{PushBack: &ir.HumanTaskPushBackConfig{RewindTo: "gate"}}}},
			map[string]string{"NOTE": "shorter"}, "with.push_back.form of human task step gate does not declare inputs: [NOTE]"},
		{"NoPushBack", dagrun.OutcomePushedBack, ir.Node{Step: ir.Step{HumanTask: task}}, nil, "does not declare with.push_back"},
		{"InputSize", dagrun.OutcomePushedBack, ir.Node{Step: ir.Step{Approval: &ir.ApprovalConfig{}}},
			map[string]string{"FEEDBACK": strings.Repeat("x", dagrun.MaxPushBackInputsSize)}, "maximum size"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			node := tt.node
			node.Step.Name = "gate"
			if node.Status == ir.NodeNotStarted {
				node.Status = ir.NodeWaiting
			}
			before := node
			_, err := decide(t, &ir.DAGRunStatus{Nodes: []*ir.Node{&node}}, "gate", dagrun.Decision{Outcome: tt.outcome, Inputs: tt.inputs})
			require.ErrorContains(t, err, tt.want)
			require.IsType(t, dagrun.DecisionRefusal(""), err)
			assert.Equal(t, before, node)
		})
	}
}
