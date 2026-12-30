// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

const chatSubDAGRunID = "child-1"

// chatDAGSpec parks on a chat step with an approval gate and on the question
// of an ask_user step.
const chatDAGSpec = `name: release
steps:
  - name: plan
    id: plan
    action: chat.completion
    with:
      provider: local
      model: test
      base_url: http://localhost:1
      prompt: Propose a plan.
      chat: true
    approval:
      prompt: Proceed with this plan?

  - name: fix
    id: fix
    action: chat.completion
    with:
      provider: local
      model: test
      base_url: http://localhost:1
      prompt: Fix the issue.
      ask_user: true
`

func newChatFixture(t *testing.T, opts ...frontendapi.APIOption) *decisionFixture {
	t.Helper()

	fixture := newWaitingRunFixture(t, chatDAGSpec, opts...)
	fixture.writeMessages(t, "plan",
		ir.LLMMessage{Role: ir.LLMRoleSystem, Content: "You plan."},
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Propose a plan."},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Plan A."},
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Shorter.", Metadata: &ir.LLMMessageMetadata{SentBy: "alice"}},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Plan B."},
	)
	fixture.writeMessages(t, "fix",
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Fix the issue."},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Which database?"},
	)
	return fixture
}

func (f *decisionFixture) writeMessages(t *testing.T, stepName string, messages ...ir.LLMMessage) {
	t.Helper()

	attempt, err := f.runs.FindAttempt(context.Background(), ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
	require.NoError(t, err)
	require.NoError(t, attempt.WriteStepMessages(context.Background(), stepName, messages))
}

// addSubRun parks a sub DAG-run of the fixture run on the chat step plan and
// returns its attempt ID.
func (f *decisionFixture) addSubRun(t *testing.T) string {
	t.Helper()

	ctx := context.Background()
	root := ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID)
	dag := &ir.DAG{Name: "child", Steps: []ir.Step{{Name: "plan", Chat: true, Approval: &ir.ApprovalConfig{}}}}
	attempt, err := f.runs.CreateAttempt(ctx, dag, time.Now(), chatSubDAGRunID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.InitialStatus(dag)
	status.DAGRunID, status.AttemptID, status.Root = chatSubDAGRunID, attempt.ID(), root
	status.Status = ir.Waiting
	status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	status.Nodes[0].Status = ir.NodeWaiting
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
	return attempt.ID()
}

// readStep returns the entry of stepName in the dagu_read target=run result.
func (f *decisionFixture) readStep(t *testing.T, stepName string) map[string]any {
	t.Helper()

	raw, err := json.Marshal(map[string]any{"target": readTargetRun, "name": decisionDAGName, "dagRunId": decisionDAGRunID})
	require.NoError(t, err)
	result, err := f.svc.readTool(context.Background(), &mcpsdk.CallToolRequest{
		Params: &mcpsdk.CallToolParamsRaw{Name: toolRead, Arguments: raw},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, result.StructuredContent)

	encoded, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	var output struct {
		Data struct {
			Steps []map[string]any `json:"steps"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(encoded, &output))
	for _, step := range output.Data.Steps {
		if step["name"] == stepName {
			return step
		}
	}
	require.Fail(t, "step not found", stepName)
	return nil
}

// A chat that waits for a message shows no approval, which the server would
// refuse, until the chat ends.
func TestReadWaitingChatStep(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t)

	plan := fixture.readStep(t, "plan")
	require.NotContains(t, plan, "approval")
	require.Equal(t, map[string]any{
		"waitingFor": "message",
		"messages": []any{
			map[string]any{"role": "user", "content": "Propose a plan."},
			map[string]any{"role": "assistant", "content": "Plan A."},
			map[string]any{"role": "user", "content": "Shorter.", "sentBy": "alice"},
			map[string]any{"role": "assistant", "content": "Plan B."},
		},
	}, plan["chat"])

	fix, ok := fixture.readStep(t, "fix")["chat"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "answer", fix["waitingFor"])

	failed, output := fixture.decide(t, context.Background(), map[string]any{"action": executeActionEndChat, "stepName": "plan"})
	require.False(t, failed, output)
	plan = fixture.readStep(t, "plan")
	require.Equal(t, map[string]any{"prompt": "Proceed with this plan?", "iteration": float64(0)}, plan["approval"])
	chat, ok := plan["chat"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "approval", chat["waitingFor"])
	require.Len(t, chat["messages"], 4)
}

// The waiting chat steps of a run share the size bound: the newest messages
// stay, and a newest one that is too long keeps its end.
func TestReadWaitingChatStepBounded(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t)
	share := chatMessagesMaxBytes / 2
	fixture.writeMessages(t, "plan",
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: strings.Repeat("a", share)},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Plan A."},
	)
	fixture.writeMessages(t, "fix",
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Fix the issue."},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: strings.Repeat("あ", share) + "Which database?"},
	)

	require.Equal(t, map[string]any{
		"waitingFor":      "message",
		"messages":        []any{map[string]any{"role": "assistant", "content": "Plan A."}},
		"messagesOmitted": float64(1),
	}, fixture.readStep(t, "plan")["chat"])

	fix, ok := fixture.readStep(t, "fix")["chat"].(map[string]any)
	require.True(t, ok)
	require.EqualValues(t, 1, fix["messagesOmitted"])
	messages, ok := fix["messages"].([]any)
	require.True(t, ok)
	require.Len(t, messages, 1)
	question, ok := messages[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, question["truncated"])
	content, ok := question["content"].(string)
	require.True(t, ok)
	require.LessOrEqual(t, len(content), share)
	require.True(t, strings.HasPrefix(content, "あ"))
	require.True(t, strings.HasSuffix(content, "Which database?"))
}

// A message is stored as written and queues the run for the turn that answers
// it, also after the chat ended and its approval gate waits.
func TestSendMessage(t *testing.T) {
	t.Parallel()

	for _, ended := range []bool{false, true} {
		fixture := newChatFixture(t)
		if ended {
			failed, output := fixture.decide(t, context.Background(), map[string]any{"action": executeActionEndChat, "stepName": "plan"})
			require.False(t, failed, output)
			require.True(t, fixture.node(t, "plan").Chat.Ended())
		}

		failed, output := fixture.decide(t, context.Background(), map[string]any{
			"action":    executeActionSendMessage,
			"stepName":  "plan",
			"message":   "  - Take plan B.\n",
			"attemptId": fixture.attemptID,
		})
		require.False(t, failed, output)
		require.Equal(t, "plan", output["stepName"])
		require.EqualValues(t, ir.Queued, output["status"])

		node := fixture.node(t, "plan")
		require.Equal(t, ir.NodeNotStarted, node.Status)
		require.False(t, node.Chat.Ended())
		require.Equal(t, "  - Take plan B.\n", node.Chat.PendingMessage().Content)
	}
}

// A message to a step that takes none, or from a read of an earlier attempt,
// changes nothing.
func TestSendMessageRefused(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t)
	gates := newDecisionFixture(t)
	for name, tc := range map[string]struct {
		fixture *decisionFixture
		args    map[string]any
		code    string
		field   any
	}{
		"StaleAttempt": {fixture, map[string]any{"stepName": "plan", "message": "hi", "attemptId": "earlier-attempt"}, executeErrorConflict, nil},
		"EmptyMessage": {fixture, map[string]any{"stepName": "plan", "message": " \n"}, executeErrorInvalidToolInput, executeFieldMessage},
		"NoStep":       {fixture, map[string]any{"message": "hi"}, executeErrorInvalidToolInput, executeFieldStepName},
		"UnknownStep":  {fixture, map[string]any{"stepName": "other", "message": "hi"}, executeErrorResourceNotFound, nil},
		"NotChatStep":  {gates, map[string]any{"stepName": "gate_a", "message": "hi"}, executeErrorInvalidToolInput, nil},
	} {
		tc.args["action"] = executeActionSendMessage
		failed, output := tc.fixture.decide(t, context.Background(), tc.args)
		require.True(t, failed, name)
		require.Equal(t, tc.code, output["code"], name)
		require.Equal(t, tc.field, output["field"], name)
	}
	require.Equal(t, ir.NodeWaiting, fixture.node(t, "plan").Status)
	require.Equal(t, ir.NodeWaiting, gates.node(t, "gate_a").Status)
}

// The attempt of a sub DAG-run's step is that of the sub DAG-run.
func TestEndChatInSubDAGRun(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t)
	attemptID := fixture.addSubRun(t)
	end := func(attemptID string) (bool, map[string]any) {
		return fixture.decide(t, context.Background(), map[string]any{
			"action": executeActionEndChat, "stepName": "plan", "subDAGRunId": chatSubDAGRunID,
			"attemptId": attemptID, "wait": true,
		})
	}

	failed, output := end(fixture.attemptID)
	require.True(t, failed)
	require.Equal(t, map[string]any{"attemptId": attemptID}, output["details"])

	failed, output = end(attemptID)
	require.False(t, failed, output)
	require.Equal(t, chatSubDAGRunID, output["subDAGRunId"])
	// The wait follows the sub DAG-run, whose approval gate now waits.
	run, ok := output["run"].(map[string]any)
	require.True(t, ok, output)
	require.Equal(t, "dagu://runs/release/run-1/sub/child-1", run["uri"])
	require.Equal(t, run["uri"], output["subRunUri"])
	require.False(t, fixture.node(t, "plan").Chat.Ended())
}

// The wait after a message returns the reply also when its turn ended the step.
// It outlasts the start of the resumed attempt, which reports waiting for the
// other chat step before the turn runs.
func TestSendMessageWait(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixture := newChatFixture(t)
	fixture.svc.watchPollInterval = 5 * time.Millisecond
	first, err := fixture.runs.FindAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
	require.NoError(t, err)
	dag, err := first.ReadDAG(ctx)
	require.NoError(t, err)
	status, err := first.ReadStatus(ctx)
	require.NoError(t, err)

	resumed, err := fixture.runs.CreateAttempt(ctx, dag, time.Now(), decisionDAGRunID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	require.NoError(t, resumed.Open(ctx))
	status.AttemptID, status.FinishedAt = resumed.ID(), ""
	fix, err := status.NodeByName("fix")
	require.NoError(t, err)
	fix.Status = ir.NodeNotStarted
	require.NoError(t, resumed.Write(ctx, *status))

	output := map[string]any{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fixture.svc.waitForRun(ctx, executeInput{
			Action: executeActionSendMessage, Name: decisionDAGName, StepName: "fix", WaitTimeoutSeconds: 10,
		}, decisionDAGRunID, output, replacedStatus{})
	}()
	select {
	case <-done:
		require.Fail(t, "the wait ended before the turn ran", output)
	case <-time.After(100 * time.Millisecond):
	}

	fixture.writeMessages(t, "fix",
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Postgres."},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Fixed."},
	)
	fix.Status = ir.NodeSucceeded
	status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	require.NoError(t, resumed.Write(ctx, *status))
	require.NoError(t, resumed.Close(ctx))
	<-done

	run, ok := output["run"].(map[string]any)
	require.True(t, ok, output)
	steps, ok := run["steps"].([]map[string]any)
	require.True(t, ok)
	require.Equal(t, "fix", steps[1]["name"])
	require.Equal(t, map[string]any{"messages": []map[string]any{
		{"role": "user", "content": "Postgres."},
		{"role": "assistant", "content": "Fixed."},
	}}, steps[1]["chat"])
}

// The wait after a message to a run that goes on with another step ends with the
// turn, and returns its reply.
func TestSendMessageWaitWhileRunning(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixture := newChatFixture(t)
	fixture.svc.watchPollInterval = 5 * time.Millisecond
	attempt, err := fixture.runs.FindAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	plan, fix := status.Nodes[0], status.Nodes[1]
	status.Status, status.FinishedAt = ir.Running, ""
	// A run on a worker needs no process here.
	status.WorkerID = "worker-1"
	plan.Status, fix.Status = ir.NodeRunning, ir.NodeRunning
	require.NoError(t, attempt.Write(ctx, *status))

	output := map[string]any{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fixture.svc.waitForRun(ctx, executeInput{
			Action: executeActionSendMessage, Name: decisionDAGName, StepName: "plan", WaitTimeoutSeconds: 10,
		}, decisionDAGRunID, output, replacedStatus{})
	}()
	select {
	case <-done:
		require.Fail(t, "the wait ended before the turn", output)
	case <-time.After(100 * time.Millisecond):
	}

	fixture.writeMessages(t, "plan",
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: "Shorter."},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "Plan C."},
	)
	plan.Status = ir.NodeWaiting
	require.NoError(t, attempt.Write(ctx, *status))
	<-done

	require.EqualValues(t, ir.Running, output["status"])
	require.Equal(t, false, output["completed"])
	run, ok := output["run"].(map[string]any)
	require.True(t, ok, output)
	steps, ok := run["steps"].([]map[string]any)
	require.True(t, ok)
	chat, ok := steps[0]["chat"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "message", chat["waitingFor"])
	messages, ok := chat["messages"].([]map[string]any)
	require.True(t, ok)
	require.Equal(t, "Plan C.", messages[len(messages)-1]["content"])
}

// A run whose message waits for a worker is at a checkpoint only when a step of
// it waits for a person: the wait goes on otherwise. Each answer names the
// worker. A step that calls a sub DAG-run may wait for the worker itself.
func TestSendMessageWaitsForWorker(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixture := newChatFixture(t)
	attempt, err := fixture.runs.FindAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	status.Conditions = ir.WithWorkerSelector(ir.NoMatchingWorkerConditions(time.Now()), map[string]string{"gpu": "true"})
	plan, fix := status.Nodes[0], status.Nodes[1]
	plan.Status = ir.NodeNotStarted
	write := func() {
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, *status))
		require.NoError(t, attempt.Close(ctx))
	}
	noWait := func(output map[string]any) string {
		return fixture.svc.recordRunStatus(ctx, runAddress{name: decisionDAGName, dagRunID: decisionDAGRunID}, output)
	}
	wait := func(output map[string]any) string {
		return fixture.svc.waitForRun(ctx, executeInput{
			Action: executeActionSendMessage, Name: decisionDAGName, StepName: "plan", WaitTimeoutSeconds: 1,
		}, decisionDAGRunID, output, replacedStatus{})
	}

	for _, tc := range []struct {
		name       string
		act        func(output map[string]any) string
		other      ir.NodeStatus
		calls      []ir.SubDAGRun
		checkpoint bool
	}{
		{name: "NoWait", act: noWait, other: ir.NodeWaiting},
		{name: "Wait", act: wait, other: ir.NodeSucceeded},
		{name: "WaitWithCallStep", act: wait, other: ir.NodeWaiting, calls: []ir.SubDAGRun{{DAGRunID: chatSubDAGRunID, DAGName: "child"}}},
		{name: "WaitWithPersonsStep", act: wait, other: ir.NodeWaiting, checkpoint: true},
	} {
		fix.Status, fix.SubRuns = tc.other, tc.calls
		write()
		output := map[string]any{}
		text := tc.act(output)
		require.Contains(t, text, "waits for a worker with {gpu: true}", tc.name)
		require.EqualValues(t, ir.Waiting, output["status"], tc.name)
		workerWait, ok := output["workerWait"].(daguapi.DAGRunCondition)
		require.True(t, ok, tc.name)
		require.Equal(t, &map[string]string{"gpu": "true"}, workerWait.WorkerSelector, tc.name)
		require.Equal(t, tc.checkpoint, strings.Contains(text, "waiting for manual action"), tc.name)
		_, details := output["run"]
		require.Equal(t, tc.checkpoint, details, tc.name)
	}
}

// An approval in a sub DAG-run tells the worker that this run waits for when
// its root tells none, as for a sub DAG-run that resumes alone.
func TestSubRunApprovalWaitsForWorker(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixture := newChatFixture(t)
	fixture.addSubRun(t)
	attempt, err := fixture.runs.FindSubAttempt(ctx, ir.NewDAGRunRef(decisionDAGName, decisionDAGRunID), chatSubDAGRunID)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	status.Conditions = ir.WithWorkerSelector(ir.NoMatchingWorkerConditions(time.Now()), map[string]string{"gpu": "true"})
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, *status))
	require.NoError(t, attempt.Close(ctx))

	input := executeInput{
		Action: executeActionApprove, Name: decisionDAGName, SubDAGRunID: chatSubDAGRunID, StepName: "plan", WaitTimeoutSeconds: 1,
	}
	for name, record := range map[string]func(context.Context, executeInput, string, map[string]any) string{
		"NoWait": fixture.svc.recordActionStatus,
		"Wait": func(ctx context.Context, input executeInput, dagRunID string, output map[string]any) string {
			return fixture.svc.waitForRun(ctx, input, dagRunID, output, replacedStatus{})
		},
	} {
		output := map[string]any{}
		require.Contains(t, record(ctx, input, decisionDAGRunID, output), "The sub DAG-run waits for a worker with {gpu: true}", name)
		require.Contains(t, output, "workerWait", name)
	}
}

func TestSendMessageRequiresExecuteRole(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t, frontendapi.WithAuthService(viewerAuth{}))
	ctx := auth.WithUser(context.Background(), auth.NewUser("viewer", "", auth.RoleViewer))

	failed, output := fixture.decide(t, ctx, map[string]any{"action": executeActionSendMessage, "stepName": "plan", "message": "hi"})
	require.True(t, failed)
	require.Equal(t, executeErrorUnauthorized, output["code"])
	require.Equal(t, ir.NodeWaiting, fixture.node(t, "plan").Status)
}

// A person's part in a chat from Dagu Cloud needs what a decision from it
// needs.
func TestRemoteSendMessageNeedsApprovalsAndAttempt(t *testing.T) {
	t.Parallel()

	fixture := newChatFixture(t)
	approvals := false
	fixture.svc.remote = &remoteCalls{approvals: func(context.Context) bool { return approvals }}
	send := map[string]any{"action": executeActionSendMessage, "stepName": "plan", "message": "hi"}

	failed, output := fixture.decide(t, context.Background(), send)
	require.True(t, failed)
	require.Equal(t, executeErrorUnauthorized, output["code"])

	approvals = true
	failed, output = fixture.decide(t, context.Background(), send)
	require.True(t, failed)
	require.Equal(t, executeFieldAttemptID, output["field"])
	require.Equal(t, ir.NodeWaiting, fixture.node(t, "plan").Status)
}
