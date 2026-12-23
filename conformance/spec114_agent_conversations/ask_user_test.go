// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec114_agent_conversations_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const (
	askFile = "ask.yaml"
	askDAG  = "spec114_ask"
)

// askWorkflow is a DAG with the top-level keys head whose step plan, with
// the keys step, has ask_user and publishes its reply as PLAN, which the
// step after it writes to after.txt.
func askWorkflow(head, step string) string {
	return fmt.Sprintf(`name: %s
working_dir: .
%s
steps:
  - id: plan
    output: PLAN
%s
  - id: after
    depends: [plan]
    run: printf '%%s\n' "${PLAN}"
    stdout: after.txt
`, askDAG, head, step)
}

// askCompletion is the step plan of chat.completion on the model at url.
func askCompletion(url string) string {
	return fmt.Sprintf(`    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: %s
      prompt: "ask:Which database?"
      stream: false
      ask_user: true`, url)
}

// A chat.completion step with ask_user waits after a turn whose model asks,
// with the question as its reply. The answer is the next user message, and
// a turn that asks nothing succeeds the step with its outputs.
func TestAskUserCompletion(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(askFile, askWorkflow("", askCompletion(model.url)))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-ask"
	step := api.step(askDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, askFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	messages := readMessages(t, step)
	require.Equal(t, assistant("Which database?"), messages[len(messages)-1])

	step.post(t, "messages", map[string]string{"message": "Postgres."}).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, askFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")
	requests := model.received()
	require.Len(t, requests, 2)
	second := requests[1]
	require.Equal(t, []chatMessage{assistant("Which database?"), user("Postgres.")}, second[len(second)-2:])
	step.post(t, "messages", map[string]string{"message": "Too late."}).expect(t, http.StatusConflict)
}

// A person ends the conversation of an ask_user step that waits on its
// question, and the step succeeds with the outputs of its last turn.
func TestAskUserEnd(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(askFile, askWorkflow("", askCompletion(model.url)))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-ask-end"
	step := api.step(askDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, askFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	step.post(t, "end-chat", nil).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, askFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "Which database?\n")
	require.Len(t, model.received(), 1)
}

// The answer that ends an ask_user step of a sub DAG-run ends the sub DAG-run,
// and the parent that waited on it goes on.
func TestSubDAGAskUser(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(subFile, fmt.Sprintf(`name: %s
working_dir: .
steps:
  - id: call
    action: dag.run
    with:
      dag: %s
  - id: done
    depends: [call]
    run: printf 'done\n'
    stdout: done.txt
---
%s`, subDAG, askDAG, askWorkflow("", askCompletion(model.url))))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-sub-ask"

	dagu.RunWithEnv(env, "start", "--run-id="+runID, subFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, subFile, "Waiting")
	child := api.waitForSubRun(t, subDAG, runID, "waiting")
	step := stepAPI{path: fmt.Sprintf("%s/dag-runs/%s/%s/sub-dag-runs/%s/steps/plan/", api.base, subDAG, runID, child)}

	step.post(t, "messages", map[string]string{"message": "Postgres."}).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, subFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")
	dagu.ExpectTextFileContent("done.txt", "done\n")
}

// The approval gate of an ask_user step opens when a turn asks nothing.
// A message sent while the gate waits runs one more turn. A push-back runs a
// turn with the step's prompt and the feedback in the same messages. The gate
// opens again when such a turn asks nothing.
func TestAskUserApproval(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(askFile, askWorkflow("", askCompletion(model.url)+`
    approval:
      prompt: Proceed?
      input: [FEEDBACK]`))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-ask-gated"
	step := api.step(askDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, askFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	step.post(t, "approve", map[string]any{}).expect(t, http.StatusBadRequest)
	step.post(t, "messages", map[string]string{"message": "Postgres."}).expect(t, http.StatusOK)
	model.waitFor(t, 2)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	step.post(t, "messages", map[string]string{"message": "MySQL instead."}).expect(t, http.StatusOK)
	model.waitFor(t, 3)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")

	step.post(t, "push-back", map[string]any{"inputs": map[string]string{"FEEDBACK": "cheaper"}}).expect(t, http.StatusOK)
	model.waitFor(t, 4)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	fourth := model.received()[3]
	require.Equal(t, []chatMessage{user("MySQL instead."), assistant("reply 3"), user("ask:Which database?")}, fourth[len(fourth)-4:len(fourth)-1])
	require.Contains(t, fourth[len(fourth)-1].Content, "FEEDBACK: cheaper")

	step.post(t, "approve", map[string]any{}).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, askFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 4\n")
}

// The fake claude of an agent.run step with ask_user asks through the tool
// bridge. The step waits with the question as the reply of its turn, the
// answer is the prompt of the next turn in the same conversation, even one
// that starts with "-", and that turn, which asks nothing, succeeds the
// step.
func TestAskUserAgent(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	dagu.WriteFile(askFile, askWorkflow(`labels: [workspace=ops]
llm: { connection: anthropic-main, model: claude-sonnet-4-6 }`, `    action: agent.run
    with:
      provider: claude
      prompt: "ask:Which database?"
      ask_user: true`))
	api := startServer(t, dagu, env)
	const runID = "spec114-ask-agent"
	step := api.step(askDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, askFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, askFile, "Waiting")
	require.Equal(t, []chatMessage{user("ask:Which database?"), assistant("Which database?")}, readMessages(t, step))

	step.post(t, "messages", map[string]string{"message": "- Postgres"}).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, askFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")
	require.Equal(t, []chatMessage{
		user("ask:Which database?"), assistant("Which database?"),
		user("- Postgres"), assistant("reply 2"),
	}, readMessages(t, step))
}
