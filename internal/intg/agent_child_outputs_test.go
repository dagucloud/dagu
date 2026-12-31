// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptedModel serves the OpenAI-compatible chat completions API with a fixed
// script of agent decisions, and records the observations it was sent.
type scriptedModel struct {
	mu       sync.Mutex
	calls    int
	tools    []string
	args     string // the arguments of every action, as JSON
	observed []string
}

func (m *scriptedModel) observations() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.observed...)
}

func (m *scriptedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)

	m.mu.Lock()
	m.observed = m.observed[:0]
	for _, msg := range req.Messages {
		if msg.Role == "tool" {
			m.observed = append(m.observed, msg.Content)
		}
	}
	turn := m.calls
	m.calls++
	m.mu.Unlock()

	message := map[string]any{"role": "assistant"}
	finish := "stop"
	if turn < len(m.tools) {
		args := cmp.Or(m.args, "{}")
		if m.tools[turn] == "set_task_status" {
			args = `{"task":"checked","status":"completed","reason":"check ran"}`
		}
		message["tool_calls"] = []map[string]any{{
			"id":       fmt.Sprintf("call_%d", turn),
			"type":     "function",
			"function": map[string]any{"name": m.tools[turn], "arguments": args},
		}}
		finish = "tool_calls"
	} else {
		message["content"] = "no further actions"
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
	})
}

// agentWithChild runs an agent whose single action is a sub-workflow,
// and returns what the agent observed when that action finished.
func agentWithChild(t *testing.T, childTail string) []string {
	t.Helper()

	_, _, model := runAgentWithChild(t, childTail, "check", "set_task_status")
	return model.observations()
}

// runAgentWithChild runs an agent that calls tools in turn. Its single action,
// check, is a sub-workflow that ends with childTail.
func runAgentWithChild(t *testing.T, childTail string, tools ...string) (test.Helper, test.DAG, *scriptedModel) {
	t.Helper()

	model := &scriptedModel{tools: tools}
	server := httptest.NewServer(model)
	t.Cleanup(server.Close)

	th := test.Setup(t)
	dag := th.DAG(t, fmt.Sprintf(`
type: agent
llm:
  provider: local
  model: test-model
  base_url: %s
  system: drive the workflow
steps:
  - name: check
    description: check the draft
    action: dag.run
    with:
      dag: check_child
tasks:
  - name: checked
    description: done when check ran
---
name: check_child
steps:
  - id: load
    run: echo scratch-value
    output: SCRATCH
%s
`, server.URL, childTail))

	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)

	return th, dag, model
}

// An action that the agent runs again lists the child runs of both turns.
func TestAgentListsChildRunsOfEveryTurn(t *testing.T) {
	t.Parallel()

	th, dag, _ := runAgentWithChild(t, "", "check", "check", "set_task_status")
	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	node, err := status.NodeByName("check")
	require.NoError(t, err)
	require.Len(t, node.SubRuns, 1)
	require.Len(t, node.SubRunsRepeated, 1)
}

// An action that calls a DAG goes on when a person acts on its wait. An approval
// in the child run finishes that run, and a push-back of the call starts another
// child run with the params that the agent gave.
//
// The agent of the first case calls the DAG twice, and each child run waits.
func TestAgentContinuesWaitingCall(t *testing.T) {
	const dagName, runID = "intg_agent_waiting_call", "agent-waiting-call"
	const approval = "    approval: {}\n"

	start := func(t *testing.T, callTail, childTail string, tools ...string) (test.Server, *ir.DAGRunStatus) {
		t.Helper()
		model := httptest.NewServer(&scriptedModel{
			tools: append(tools, "set_task_status"), args: `{"TOPIC":"cats"}`,
		})
		t.Cleanup(model.Close)
		server := test.SetupServer(t)
		spec := fmt.Sprintf(`
type: agent
llm:
  provider: local
  model: test-model
  base_url: %s
steps:
  - name: check
    action: dag.run
    with:
      dag: check_child
%stasks:
  - name: checked
    description: done when check ran
---
name: check_child
params:
  - TOPIC: dogs
steps:
  - id: review
    run: echo "${TOPIC}"
    output: REVIEWED
%s`, model.URL, callTail, childTail)
		server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
			ExpectStatus(http.StatusCreated).Send(t)
		id := runID
		server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &id}).
			ExpectStatus(http.StatusOK).Send(t)
		return server, waitForDAGRunStatus(t, server, dagName, runID, ir.Waiting)
	}
	reviewed := func(t *testing.T, server test.Server, childID string) string {
		t.Helper()
		attempt, err := server.DAGRunRepository.FindSubAttempt(server.Context, ir.NewDAGRunRef(dagName, runID), childID)
		require.NoError(t, err)
		status, err := attempt.ReadStatus(server.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)
		return test.StatusOutputValue(t, status, "REVIEWED")
	}
	childOf := func(t *testing.T, status *ir.DAGRunStatus) string {
		t.Helper()
		runs := nodeByName(t, status, "check").SubRuns
		require.Len(t, runs, 1)
		return runs[0].DAGRunID
	}
	waitForOtherChild := func(t *testing.T, server test.Server, childID string) *ir.DAGRunStatus {
		t.Helper()
		return waitForRunProgress(t, server, ir.NewDAGRunRef(dagName, runID), "the call should wait on another child run", func(status *ir.DAGRunStatus) bool {
			runs := nodeByName(t, status, "check").SubRuns
			return status.Status == ir.Waiting && len(runs) == 1 && runs[0].DAGRunID != childID
		})
	}
	runURL := "/api/v1/dag-runs/" + dagName + "/" + runID

	t.Run("ApprovalInChild", func(t *testing.T) {
		parallelUnlessWindows(t)

		server, status := start(t, "", approval, "check", "check")
		first := childOf(t, status)
		approve := func(childID string) {
			server.Client().Post(runURL+"/sub-dag-runs/"+childID+"/steps/review/approve", api.ApproveStepRequest{}).
				ExpectStatus(http.StatusOK).Send(t)
		}
		approve(first)
		second := childOf(t, waitForOtherChild(t, server, first))
		approve(second)
		done := waitForDAGRunStatus(t, server, dagName, runID, ir.Succeeded)
		require.Equal(t, ir.NodeSucceeded, nodeByName(t, done, "check").Status)
		for _, childID := range []string{first, second} {
			require.Equal(t, "cats", reviewed(t, server, childID))
		}
	})

	t.Run("PushBackOfCall", func(t *testing.T) {
		parallelUnlessWindows(t)

		server, waiting := start(t, approval, "", "check")
		first := childOf(t, waiting)
		server.Client().Post(runURL+"/steps/check/push-back", api.PushBackStepRequest{}).
			ExpectStatus(http.StatusOK).Send(t)
		again := waitForOtherChild(t, server, first)
		second := childOf(t, again)
		require.Equal(t, "cats", reviewed(t, server, second))

		var agent struct{ Events []agentloop.Event }
		require.NoError(t, json.Unmarshal(nodeByName(t, again, ir.AgentStepName).AgentState, &agent))
		require.Len(t, agent.Events, 1)
		require.Equal(t, second, agent.Events[0].ChildDAGRunID, "the timeline links to the latest child run")
		require.Equal(t, 1, agent.Events[0].Attempt)
	})

	// The saved inputs are masked, so another child run would get the mask.
	t.Run("PushBackOfCallWithSecretInput", func(t *testing.T) {
		parallelUnlessWindows(t)

		secret := filepath.Join(t.TempDir(), "topic")
		require.NoError(t, os.WriteFile(secret, []byte("cats"), 0o600))
		server, _ := start(t, approval+fmt.Sprintf("secrets:\n  - {name: HIDDEN, provider: file, key: %q}\n", secret), "", "check")
		server.Client().Post(runURL+"/steps/check/push-back", api.PushBackStepRequest{}).
			ExpectStatus(http.StatusOK).Send(t)
		done := waitForDAGRunStatus(t, server, dagName, runID, ir.PartiallySucceeded)
		check := nodeByName(t, done, "check")
		require.Equal(t, ir.NodeFailed, check.Status)
		require.Contains(t, check.Error, "the inputs hold a secret")
	})
}

func TestAgentObservesDeclaredChildOutputs(t *testing.T) {
	t.Parallel()

	observed := agentWithChild(t, `  - id: publish
    depends: [load]
    action: outputs.write
    with:
      values:
        verdict: clean`)

	require.NotEmpty(t, observed)
	assert.Contains(t, observed[0], `outputs: {"verdict":"clean"}`)
	// The child declared its surface, so its internal variables are not appended
	// on top of it.
	assert.NotContains(t, observed[0], "SCRATCH")
}

func TestAgentObservesChildVariablesWhenNothingIsDeclared(t *testing.T) {
	t.Parallel()

	observed := agentWithChild(t, "")

	require.NotEmpty(t, observed)
	assert.Contains(t, observed[0], "SCRATCH=scratch-value")
}
