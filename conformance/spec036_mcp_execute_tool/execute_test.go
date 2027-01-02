// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec036_mcp_execute_tool_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/conformance/mcptest"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/test"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func callExecute(t *testing.T, session *mcpsdk.ClientSession, arguments map[string]any) *mcpsdk.CallToolResult {
	t.Helper()

	ctx := mcptest.Context(t)
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "dagu_execute",
		Arguments: arguments,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	return result
}

func requireExecuteError(t *testing.T, result *mcpsdk.CallToolResult, code, field string) {
	t.Helper()

	require.True(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.Equal(t, code, output["code"])
	require.NotEmpty(t, output["message"])
	if field != "" {
		require.Equal(t, field, output["field"])
	}
}

func TestExecuteStartWithWaitReturnsRunResult(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_execute_wait", `steps:
  - name: main
    run: "echo done"
    output: RESULT
`)
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action":             "start",
		"name":               "mcp_execute_wait",
		"wait":               true,
		"waitTimeoutSeconds": 30,
	})
	require.False(t, result.IsError)

	output := mcptest.StructuredMap(t, result)
	require.Equal(t, "start", output["action"])
	require.Equal(t, "dag", output["targetType"])
	require.NotEmpty(t, output["dagRunId"])
	require.NotEmpty(t, output["runUri"])
	require.Equal(t, true, output["completed"])

	run, ok := output["run"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "mcp_execute_wait", run["name"])
	require.NotEmpty(t, run["statusLabel"])
	require.Equal(t, map[string]any{"result": "done"}, run["outputs"])

	steps, ok := run["steps"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, steps)
	step, ok := steps[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "main", step["name"])
}

func TestExecuteStartWithWaitReturnsAtWaitingCheckpoint(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateWaitingDAG(t, "mcp_execute_waiting")
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action":             "start",
		"name":               "mcp_execute_waiting",
		"wait":               true,
		"waitTimeoutSeconds": 30,
	})
	require.False(t, result.IsError)

	output := mcptest.StructuredMap(t, result)
	// A checkpoint is not completion; the run resumes only once an operator acts.
	require.Equal(t, false, output["completed"])
	require.Equal(t, "waiting", output["statusLabel"])

	// A run stopped at a checkpoint carries the detail an operator needs; a run
	// that merely timed out reports no detail at all.
	run, ok := output["run"].(map[string]any)
	require.Truef(t, ok, "wait returned no run details (completed=%v, statusLabel=%v)",
		output["completed"], output["statusLabel"])
	steps, ok := run["steps"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, steps)

	humanTask, ok := stepNamed(t, steps, "release_review")["humanTask"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Choose the release target", humanTask["prompt"])
	require.NotEmpty(t, humanTask["form"])
}

// stepNamed finds a step by name, since the two waiting steps in the fixture
// are independent and the checkpoint does not order them.
func stepNamed(t *testing.T, steps []any, name string) map[string]any {
	t.Helper()

	for _, raw := range steps {
		step, ok := raw.(map[string]any)
		require.True(t, ok)
		if step["name"] == name {
			return step
		}
	}
	t.Fatalf("run details have no step named %q", name)
	return nil
}

func TestExecuteStartAcceptsParamsObject(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_execute_params", `params:
  - MSG: hello
steps:
  - name: main
    run: "echo ${params.MSG}"
`)
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action": "start",
		"name":   "mcp_execute_params",
		"params": map[string]any{"MSG": "world"},
		"wait":   true,
	})
	require.False(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.Equal(t, true, output["completed"])
}

// A run started for a slot gets that slot's window; a time no schedule fires
// is accepted with a warning.
func TestExecuteStartForScheduleSlot(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_execute_slot", `schedule: "0 * * * *"
steps:
  - name: main
    run: "echo done"
`)
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action":       "start",
		"name":         "mcp_execute_slot",
		"scheduleTime": "2026-03-13T12:10:00Z",
		"wait":         true,
	})
	require.False(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.Equal(t, true, output["completed"])
	warnings, ok := output["warnings"].([]any)
	require.True(t, ok)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "is not a fire time of the schedule")

	future := callExecute(t, session, map[string]any{
		"action":       "start",
		"name":         "mcp_execute_slot",
		"scheduleTime": "2999-01-01T00:00:00Z",
	})
	require.True(t, future.IsError)
}

func TestExecuteInputErrorsAreStructured(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")

	tests := []struct {
		name      string
		arguments map[string]any
		field     string
	}{
		{
			name:      "unknown action",
			arguments: map[string]any{"action": "restart"},
			field:     "action",
		},
		{
			name:      "unknown field",
			arguments: map[string]any{"action": "start", "name": "etl", "force": true},
			field:     "force",
		},
		{
			name:      "retry requires dagRunId",
			arguments: map[string]any{"action": "retry", "name": "etl"},
			field:     "dagRunId",
		},
		{
			name:      "retry rejects attemptId",
			arguments: map[string]any{"action": "retry", "name": "etl", "dagRunId": "run-1", "stepName": "load", "attemptId": "att-1"},
			field:     "attemptId",
		},
		{
			name:      "retry with failureId requires stepName",
			arguments: map[string]any{"action": "retry", "name": "etl", "dagRunId": "run-1", "failureId": "f-1"},
			field:     "stepName",
		},
		{
			name:      "retry with bypassPreconditions requires stepName",
			arguments: map[string]any{"action": "retry", "name": "etl", "dagRunId": "run-1", "bypassPreconditions": true},
			field:     "stepName",
		},
		{
			name:      "wait timeout requires wait",
			arguments: map[string]any{"action": "start", "name": "etl", "waitTimeoutSeconds": 10},
			field:     "waitTimeoutSeconds",
		},
		{
			name:      "inline spec requires name",
			arguments: map[string]any{"action": "start", "spec": "steps: []"},
			field:     "name",
		},
		{
			name:      "start rejects enqueue-only field",
			arguments: map[string]any{"action": "start", "name": "etl", "queue": "batch"},
			field:     "queue",
		},
		{
			name:      "retry rejects scheduleTime",
			arguments: map[string]any{"action": "retry", "name": "etl", "dagRunId": "run-1", "scheduleTime": "latest"},
			field:     "scheduleTime",
		},
		{
			name:      "inline spec rejects scheduleTime",
			arguments: map[string]any{"action": "start", "name": "etl", "spec": "steps: []", "scheduleTime": "latest"},
			field:     "scheduleTime",
		},
		{
			name:      "set_status requires a status it can set",
			arguments: map[string]any{"action": "set_status", "name": "etl", "dagRunId": "run-1", "stepName": "load", "status": "running"},
			field:     "status",
		},
		{
			name:      "set_status refuses an output that is not a string",
			arguments: map[string]any{"action": "set_status", "name": "etl", "dagRunId": "run-1", "stepName": "load", "status": "succeeded", "outputs": map[string]any{"url": nil}},
			field:     "outputs",
		},
		{
			name:      "hold requires stepName",
			arguments: map[string]any{"action": "hold", "name": "etl", "dagRunId": "run-1"},
			field:     "stepName",
		},
		{
			name:      "setup_identity requires a DAG or a connection",
			arguments: map[string]any{"action": "setup_identity"},
			field:     "name",
		},
		{
			name:      "setup_identity requires a known format",
			arguments: map[string]any{"action": "setup_identity", "name": "etl", "format": "json"},
			field:     "format",
		},
		{
			name:      "test_identity rejects format",
			arguments: map[string]any{"action": "test_identity", "name": "etl", "format": "cli"},
			field:     "format",
		},
		{
			name:      "start rejects identity",
			arguments: map[string]any{"action": "start", "name": "etl", "identity": "warehouse"},
			field:     "identity",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := callExecute(t, session, tt.arguments)
			requireExecuteError(t, result, "invalid_tool_input", tt.field)
		})
	}
}

func TestExecuteStartUnknownDAGReturnsNotFound(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action": "start",
		"name":   "does-not-exist",
	})
	requireExecuteError(t, result, "resource_not_found", "")
}

// readRun returns the Spec 021 run detail model of a root run, or of its
// sub-DAG run when subRunID is not empty.
func readRun(t *testing.T, session *mcpsdk.ClientSession, name, dagRunID, subRunID string) map[string]any {
	t.Helper()

	arguments := map[string]any{"target": "run", "name": name, "dagRunId": dagRunID}
	if subRunID != "" {
		arguments["subRunId"] = subRunID
	}
	result, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{
		Name:      "dagu_read",
		Arguments: arguments,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	data, ok := mcptest.StructuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	return data
}

// pollRun reads a run's detail model for a poll, reporting a failed read to c
// so the poll tries again.
func pollRun(t *testing.T, c *assert.CollectT, session *mcpsdk.ClientSession, name, dagRunID, subRunID string) (map[string]any, bool) {
	arguments := map[string]any{"target": "run", "name": name, "dagRunId": dagRunID}
	if subRunID != "" {
		arguments["subRunId"] = subRunID
	}
	result, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{
		Name:      "dagu_read",
		Arguments: arguments,
	})
	if !assert.NoError(c, err) || !assert.False(c, result.IsError, "dagu_read failed") {
		return nil, false
	}
	run, ok := mcptest.StructuredMap(t, result)["data"].(map[string]any)
	return run, assert.True(c, ok)
}

func readStep(t *testing.T, run map[string]any, name string) map[string]any {
	t.Helper()

	steps, ok := run["steps"].([]any)
	require.True(t, ok)
	return stepNamed(t, steps, name)
}

func requireAttemptID(t *testing.T, run map[string]any) string {
	t.Helper()

	attemptID, ok := run["attemptId"].(string)
	require.True(t, ok)
	require.NotEmpty(t, attemptID)
	return attemptID
}

// Deciding both steps of the waiting fixture lets the run resume and use the
// values the decisions supplied.
func TestExecuteDecisionsResumeWaitingRun(t *testing.T) {
	t.Parallel()
	const dagName = "mcp_execute_decide"

	server := mcptest.NewServer(t)
	dagRunID := server.CreateWaitingRun(t, dagName)
	session := server.Connect(t, "")
	attemptID := requireAttemptID(t, readRun(t, session, dagName, dagRunID, ""))

	result := callExecute(t, session, map[string]any{
		"action":    "approve",
		"name":      dagName,
		"dagRunId":  dagRunID,
		"stepName":  "release_review",
		"inputs":    map[string]any{"environment": "production"},
		"attemptId": attemptID,
	})
	require.False(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.Equal(t, "approve", output["action"])
	require.Equal(t, "run", output["targetType"])
	require.Equal(t, dagName, output["dagName"])
	require.Equal(t, dagRunID, output["dagRunId"])
	require.Equal(t, "release_review", output["stepName"])
	require.Equal(t, "dagu://runs/"+dagName+"/"+dagRunID, output["runUri"])
	// The approval gate still holds the run.
	require.Equal(t, "waiting", output["statusLabel"])

	result = callExecute(t, session, map[string]any{
		"action":             "approve",
		"name":               dagName,
		"dagRunId":           dagRunID,
		"stepName":           "deploy_gate",
		"inputs":             map[string]any{"ticket": "CHG-42"},
		"attemptId":          attemptID,
		"wait":               true,
		"waitTimeoutSeconds": 25,
	})
	require.False(t, result.IsError)
	output = mcptest.StructuredMap(t, result)
	require.Equal(t, true, output["completed"])
	require.Equal(t, "succeeded", output["statusLabel"])

	run, ok := output["run"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "succeeded", readStep(t, run, "release_review")["statusLabel"])
	require.Equal(t, "succeeded", readStep(t, run, "deploy_gate")["statusLabel"])
	require.Equal(t, "succeeded", readStep(t, run, "record_release")["statusLabel"])
}

func TestExecuteRejectEndsRun(t *testing.T) {
	t.Parallel()
	const dagName = "mcp_execute_reject"

	server := mcptest.NewServer(t)
	dagRunID := server.CreateWaitingRun(t, dagName)
	session := server.Connect(t, "")

	result := callExecute(t, session, map[string]any{
		"action":   "reject",
		"name":     dagName,
		"dagRunId": dagRunID,
		"stepName": "deploy_gate",
		"reason":   "change window closed",
	})
	require.False(t, result.IsError)
	require.Equal(t, "rejected", mcptest.StructuredMap(t, result)["statusLabel"])

	run := readRun(t, session, dagName, dagRunID, "")
	require.Equal(t, "rejected", run["statusLabel"])
	require.Equal(t, "rejected", readStep(t, run, "deploy_gate")["statusLabel"])
}

// A push-back resumes the run in a new attempt, so a decision based on the
// attempt read before the push-back is refused.
func TestExecuteRefusesDecisionFromEarlierAttempt(t *testing.T) {
	t.Parallel()
	const dagName = "mcp_execute_push_back"

	server := mcptest.NewServer(t)
	dagRunID := server.CreateWaitingRun(t, dagName)
	session := server.Connect(t, "")
	earlier := requireAttemptID(t, readRun(t, session, dagName, dagRunID, ""))

	result := callExecute(t, session, map[string]any{
		"action":    "push_back",
		"name":      dagName,
		"dagRunId":  dagRunID,
		"stepName":  "deploy_gate",
		"inputs":    map[string]any{"ticket": "CHG-43"},
		"attemptId": earlier,
	})
	require.False(t, result.IsError)

	var current string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		// A read can fail while the run's new attempt starts, so a failed
		// read is polled again rather than failing the test.
		run, ok := pollRun(t, c, session, dagName, dagRunID, "")
		if !ok {
			return
		}
		current, _ = run["attemptId"].(string)
		assert.NotEqual(c, earlier, current)
		assert.Equal(c, "waiting", readStep(t, run, "deploy_gate")["statusLabel"])
		// The gate waits before the run does, and only a waiting run takes a decision.
		assert.Equal(c, "waiting", run["statusLabel"])
	}, mcptest.Timeout, 250*time.Millisecond, "the pushed-back run never waited again in a new attempt")

	result = callExecute(t, session, map[string]any{
		"action":    "approve",
		"name":      dagName,
		"dagRunId":  dagRunID,
		"stepName":  "deploy_gate",
		"inputs":    map[string]any{"ticket": "CHG-43"},
		"attemptId": earlier,
	})
	requireExecuteError(t, result, "conflict", "")
	details, ok := mcptest.StructuredMap(t, result)["details"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, current, details["attemptId"])
	require.Equal(t, "waiting", readStep(t, readRun(t, session, dagName, dagRunID, ""), "deploy_gate")["statusLabel"])

	result = callExecute(t, session, map[string]any{
		"action":    "approve",
		"name":      dagName,
		"dagRunId":  dagRunID,
		"stepName":  "deploy_gate",
		"inputs":    map[string]any{"ticket": "CHG-43"},
		"attemptId": current,
	})
	require.False(t, result.IsError)
}

// A step of a sub-DAG run is decided in that run. The approval gate of the step
// that called it opens once that run has succeeded.
func TestExecuteDecidesSubDAGRunStep(t *testing.T) {
	t.Parallel()
	const (
		parentName = "mcp_execute_parent"
		childName  = "mcp_execute_child"
	)

	server := mcptest.NewServer(t)
	server.CreateDAG(t, childName, `steps:
  - name: child_gate
    run: "true"
    approval:
      prompt: Approve the child
`)
	server.CreateDAG(t, parentName, `steps:
  - name: call_child
    action: dag.run
    with:
      dag: `+childName+`
    approval:
      prompt: Approve the call
`)
	dagRunID := server.StartDAG(t, parentName)
	server.WaitForDAGRunStatus(t, parentName, dagRunID, api.StatusWaiting)
	session := server.Connect(t, "")

	subRuns, ok := readStep(t, readRun(t, session, parentName, dagRunID, ""), "call_child")["subRuns"].([]any)
	require.True(t, ok)
	require.Len(t, subRuns, 1)
	subRun, ok := subRuns[0].(map[string]any)
	require.True(t, ok)
	subRunID, ok := subRun["dagRunId"].(string)
	require.True(t, ok)

	child := readRun(t, session, parentName, dagRunID, subRunID)
	require.Contains(t, readStep(t, child, "child_gate"), "approval")

	result := callExecute(t, session, map[string]any{
		"action":   "approve",
		"name":     parentName,
		"dagRunId": dagRunID,
		"stepName": "call_child",
	})
	requireExecuteError(t, result, "invalid_tool_input", "")
	require.Contains(t, mcptest.StructuredMap(t, result)["message"], subRunID)
	require.Equal(t, "waiting", readStep(t, readRun(t, session, parentName, dagRunID, ""), "call_child")["statusLabel"])

	result = callExecute(t, session, map[string]any{
		"action":      "approve",
		"name":        parentName,
		"dagRunId":    dagRunID,
		"subDAGRunId": subRunID,
		"stepName":    "child_gate",
		"attemptId":   requireAttemptID(t, child),
	})
	require.False(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.Equal(t, subRunID, output["subDAGRunId"])
	require.Equal(t, "child_gate", output["stepName"])

	require.NotEqual(t, "waiting", readStep(t, readRun(t, session, parentName, dagRunID, subRunID), "child_gate")["statusLabel"])

	// The approval resumes the parent run in a new `dagu retry` process, which
	// finishes the child and then waits for the approval of the call.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		run, ok := pollRun(t, c, session, parentName, dagRunID, "")
		if !ok || !assert.Equal(c, "waiting", run["statusLabel"]) {
			return
		}
		if child, ok := pollRun(t, c, session, parentName, dagRunID, subRunID); ok {
			assert.Equal(c, "succeeded", child["statusLabel"])
		}
	}, mcptest.Timeout, 250*time.Millisecond, "the call never waited for its approval after its child run succeeded")

	result = callExecute(t, session, map[string]any{
		"action":   "approve",
		"name":     parentName,
		"dagRunId": dagRunID,
		"stepName": "call_child",
	})
	require.False(t, result.IsError)
	// Waiting for the parent keeps the process that resumes it inside the test's home.
	server.WaitForDAGRunStatus(t, parentName, dagRunID, api.StatusSuccess)
}

// A failed step is retried in the attempt that still runs another branch, and a
// request for a settled failure never starts a new attempt. A step whose result a
// later step used is refused with the name of that step. In a child run that has
// ended, includeDownstream lifts that refusal, and the later step runs again.
func TestExecuteRetryInRunningRun(t *testing.T) {
	t.Parallel()
	const name, child = "retry_running", "retry_running_child"
	server := mcptest.NewServer(t)
	dir := t.TempDir()
	fixed, finish := filepath.Join(dir, "fixed"), filepath.Join(dir, "finish")
	release := func(path string) { require.NoError(t, os.WriteFile(path, nil, 0600)) }
	load := test.ForOS(
		"test -f "+test.PosixQuote(fixed),
		"if (-not (Test-Path -LiteralPath "+test.PowerShellQuote(fixed)+")) { exit 1 }",
	)
	server.CreateDAG(t, child, fmt.Sprintf(`type: graph
steps:
  - name: child_load
    run: %q
    continue_on: failed
  - name: child_check
    run: echo check
    depends: [child_load]
`, load))
	server.CreateDAG(t, name, fmt.Sprintf(`type: graph
steps:
  - name: load
    run: %q
  - name: call
    action: dag.run
    with:
      dag: %s
  - name: hold
    run: %q
  - name: optional
    run: exit 1
    continue_on: failed
  - name: report
    run: echo report
    depends: [optional]
`,
		load, child,
		test.ForOS(
			"while [ ! -f "+test.PosixQuote(finish)+" ]; do sleep 0.05; done",
			"while (-not (Test-Path -LiteralPath "+test.PowerShellQuote(finish)+")) { Start-Sleep -Milliseconds 50 }",
		),
	))
	runID := server.StartDAG(t, name)
	defer release(finish)
	session := server.Connect(t, "")

	var run map[string]any
	var failureID string
	require.Eventually(t, func() bool {
		run = readRun(t, session, name, runID, "")
		failureID, _ = readStep(t, run, "load")["failureId"].(string)
		return failureID != "" && readStep(t, run, "call")["statusLabel"] == "partially_succeeded" &&
			readStep(t, run, "report")["statusLabel"] == "succeeded"
	}, 20*time.Second, 100*time.Millisecond)
	attemptID := requireAttemptID(t, run)
	require.NotContains(t, readStep(t, run, "load"), "retryRefusal")
	require.Contains(t, readStep(t, run, "optional")["retryRefusal"], `"report"`)
	require.NotContains(t, readStep(t, run, "optional"), "retryNeedsDownstream")

	used := map[string]any{"action": "retry", "name": name, "dagRunId": runID, "stepName": "optional"}
	refused := callExecute(t, session, used)
	requireExecuteError(t, refused, "conflict", "")
	require.Contains(t, mcptest.StructuredMap(t, refused)["message"], `"report"`)
	used["includeDownstream"] = true
	requireExecuteError(t, callExecute(t, session, used), "conflict", "")

	args := map[string]any{
		"action": "retry", "name": name, "dagRunId": runID, "stepName": "load", "failureId": "stale",
	}
	requireExecuteError(t, callExecute(t, session, args), "conflict", "")

	release(fixed)
	args["failureId"] = failureID
	result := callExecute(t, session, args)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	requireExecuteError(t, callExecute(t, session, args), "conflict", "")

	childRunID := readStep(t, run, "call")["subRuns"].([]any)[0].(map[string]any)["dagRunId"].(string)
	childRun := readRun(t, session, name, runID, childRunID)
	require.Contains(t, readStep(t, childRun, "child_load")["retryRefusal"], `"child_check"`)
	require.Equal(t, true, readStep(t, childRun, "child_load")["retryNeedsDownstream"])
	checked := readStep(t, childRun, "child_check")["startedAt"]
	childRetry := map[string]any{
		"action": "retry", "name": name, "dagRunId": runID, "subDAGRunId": childRunID, "stepName": "child_load",
	}
	refused = callExecute(t, session, childRetry)
	requireExecuteError(t, refused, "conflict", "")
	require.Contains(t, mcptest.StructuredMap(t, refused)["message"], `"child_check"`)
	childRetry["includeDownstream"] = true
	result = callExecute(t, session, childRetry)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	require.Eventually(t, func() bool {
		return readStep(t, readRun(t, session, name, runID, ""), "call")["statusLabel"] == "succeeded"
	}, 20*time.Second, 100*time.Millisecond)
	check := readStep(t, readRun(t, session, name, runID, childRunID), "child_check")
	require.Equal(t, "succeeded", check["statusLabel"])
	require.NotEqual(t, checked, check["startedAt"])

	release(finish)
	server.WaitForDAGRunStatus(t, name, runID, api.StatusPartialSuccess)
	requireExecuteError(t, callExecute(t, session, args), "conflict", "")
	require.Equal(t, attemptID, requireAttemptID(t, readRun(t, session, name, runID, "")))
}

// The work of a failed step is done by hand while the run is running: the step
// gets a status and the output that a later step reads. Another step is on hold
// until it is released.
func TestExecuteSetStatusAndHold(t *testing.T) {
	t.Parallel()
	const name = "set_status_and_hold"
	server := mcptest.NewServer(t)
	finish := filepath.Join(t.TempDir(), "finish")
	server.CreateDAG(t, name, fmt.Sprintf(`type: graph
steps:
  - id: build
    run: exit 1
  - id: deploy
    action: outputs.write
    with:
      values:
        result: deploy ${steps.build.outputs.url}
    depends: [build]
  - id: lint
    run: %q
  - id: announce
    run: echo done
    depends: [lint]
outputs:
  result: ${deploy.outputs.result}
`, test.ForOS(
		"while [ ! -f "+test.PosixQuote(finish)+" ]; do sleep 0.05; done",
		"while (-not (Test-Path -LiteralPath "+test.PowerShellQuote(finish)+")) { Start-Sleep -Milliseconds 50 }",
	)))
	runID := server.StartDAG(t, name)
	defer func() { _ = os.WriteFile(finish, nil, 0600) }()
	session := server.Connect(t, "")
	call := func(action, step string, more map[string]any) *mcpsdk.CallToolResult {
		args := map[string]any{"action": action, "name": name, "dagRunId": runID, "stepName": step}
		maps.Copy(args, more)
		return callExecute(t, session, args)
	}
	stepStatus := func(step, status string) func() bool {
		return func() bool { return readStep(t, readRun(t, session, name, runID, ""), step)["statusLabel"] == status }
	}

	require.Eventually(t, stepStatus("build", "failed"), 20*time.Second, 100*time.Millisecond)
	held := call("hold", "announce", nil)
	require.False(t, held.IsError, "%+v", held.StructuredContent)
	require.Contains(t, readStep(t, readRun(t, session, name, runID, ""), "announce"), "hold")

	done := map[string]any{"status": "succeeded", "failureId": readStep(t, readRun(t, session, name, runID, ""), "build")["failureId"]}
	refused := call("set_status", "build", done)
	requireExecuteError(t, refused, "invalid_tool_input", "outputs")
	missing := mcptest.StructuredMap(t, refused)["details"].(map[string]any)["outputs"].([]any)
	require.Len(t, missing, 1)
	require.Equal(t, "url", missing[0].(map[string]any)["name"])
	require.Equal(t, []any{"deploy"}, missing[0].(map[string]any)["readBy"])

	done["outputs"] = map[string]any{"url": "https://example.com/pkg"}
	set := call("set_status", "build", done)
	require.False(t, set.IsError, "%+v", set.StructuredContent)
	require.Eventually(t, stepStatus("deploy", "succeeded"), 20*time.Second, 100*time.Millisecond)

	require.NoError(t, os.WriteFile(finish, nil, 0600))
	server.WaitForDAGRunStatus(t, name, runID, api.StatusWaiting)
	require.Equal(t, "on_hold", readStep(t, readRun(t, session, name, runID, ""), "announce")["statusLabel"])
	released := call("release", "announce", map[string]any{"wait": true})
	require.False(t, released.IsError, "%+v", released.StructuredContent)
	output := mcptest.StructuredMap(t, released)
	require.Equal(t, "succeeded", output["statusLabel"])
	require.Equal(t, "deploy https://example.com/pkg", output["run"].(map[string]any)["outputs"].(map[string]any)["result"])
}

func TestExecuteNestedRetry(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	countsDir := t.TempDir()
	record := func(step string) string {
		prefix := test.ShellPath(countsDir) + "/"
		return test.ForOS(
			fmt.Sprintf(`echo ran >> %s"$DAG_RUN_ID.%s"`, test.PosixQuote(prefix), step),
			fmt.Sprintf("Add-Content -LiteralPath (%s + $env:DAG_RUN_ID + '.%s') -Value ran", test.PowerShellQuote(prefix), step),
		)
	}
	leafSpec := fmt.Sprintf(`type: graph
params:
  - SHARD: first
steps:
  - name: build
    run: %q
  - name: publish
    run: %q
    depends: [build]
  - name: independent
    run: %q
`, record("build"), record("publish"), record("independent"))
	server.CreateDAG(t, "retry_leaf", leafSpec)
	server.CreateDAG(t, "retry_middle", `params:
  - GROUP: first
steps:
  - name: inner
    action: dag.run
    with:
      dag: retry_leaf
    parallel:
      items:
        - SHARD: first
        - SHARD: second
`)
	const name = "retry_root"
	server.CreateDAG(t, name, `steps:
  - name: outer
    action: dag.run
    with:
      dag: retry_middle
    parallel:
      items:
        - GROUP: first
        - GROUP: second
`)
	runID := server.StartDAG(t, name)
	server.WaitForDAGRunStatus(t, name, runID, api.StatusSuccess)
	session := server.Connect(t, "")
	children := func(run map[string]any, step string) []string {
		t.Helper()
		runs, ok := readStep(t, run, step)["subRuns"].([]any)
		require.True(t, ok)
		require.Len(t, runs, 2)
		return []string{runs[0].(map[string]any)["dagRunId"].(string), runs[1].(map[string]any)["dagRunId"].(string)}
	}

	middleIDs := children(readRun(t, session, name, runID, ""), "outer")
	leafIDs := children(readRun(t, session, name, runID, middleIDs[0]), "inner")
	before := make(map[string]string)
	for _, id := range []string{"", middleIDs[0], middleIDs[1], leafIDs[0], leafIDs[1]} {
		before[id] = requireAttemptID(t, readRun(t, session, name, runID, id))
	}
	args := map[string]any{
		"action": "retry", "name": name, "dagRunId": runID,
		"subDAGRunId": leafIDs[0], "stepName": "build", "includeDownstream": true, "dryRun": true,
	}
	result := callExecute(t, session, args)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	plan, ok := mcptest.StructuredMap(t, result)["retryPlan"].([]any)
	require.True(t, ok)
	require.Len(t, plan, 3)
	require.Equal(t, []any{middleIDs[1]}, plan[0].(map[string]any)["reusedSubDAGRunIds"])
	require.Equal(t, []any{leafIDs[1]}, plan[1].(map[string]any)["reusedSubDAGRunIds"])
	require.Equal(t, []any{"build", "publish"}, plan[2].(map[string]any)["rerunSteps"])
	require.Equal(t, []any{"independent"}, plan[2].(map[string]any)["preservedSteps"])
	for id, attempt := range before {
		require.Equal(t, attempt, requireAttemptID(t, readRun(t, session, name, runID, id)))
	}

	assertCounts := func(runID string, counts ...int) {
		t.Helper()
		for i, step := range []string{"build", "publish", "independent"} {
			data, err := os.ReadFile(filepath.Join(countsDir, runID+"."+step))
			require.NoError(t, err)
			require.Len(t, strings.Fields(string(data)), counts[i], "%s/%s", runID, step)
		}
	}
	assertCounts(leafIDs[0], 1, 1, 1)
	assertCounts(leafIDs[1], 1, 1, 1)

	retry := maps.Clone(args)
	delete(retry, "dryRun")
	retry["wait"] = true
	result = callExecute(t, session, retry)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	retried := mcptest.StructuredMap(t, result)
	require.Equal(t, true, retried["completed"])
	require.Equal(t, "succeeded", retried["statusLabel"])
	require.NotEqual(t, before[""], requireAttemptID(t, retried["run"].(map[string]any)))
	assertCounts(leafIDs[0], 2, 2, 1)
	assertCounts(leafIDs[1], 1, 1, 1)

	for _, id := range []string{middleIDs[0], leafIDs[0]} {
		require.NotEqual(t, before[id], requireAttemptID(t, readRun(t, session, name, runID, id)))
	}
	for _, id := range []string{middleIDs[1], leafIDs[1]} {
		require.Equal(t, before[id], requireAttemptID(t, readRun(t, session, name, runID, id)))
	}
	// A definition edit before the preview can turn a previously preserved
	// step into a descendant. The preview must decline that stale plan.
	changed, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{
		Name: "dagu_change", Arguments: map[string]any{
			"mode": "apply", "type": "upsert_dag", "name": "retry_leaf",
			"spec": leafSpec + "    depends: [build]\n",
		},
	})
	require.NoError(t, err)
	require.False(t, changed.IsError, "%+v", changed.StructuredContent)
	leafAttempt := requireAttemptID(t, readRun(t, session, name, runID, leafIDs[0]))
	result = callExecute(t, session, args)
	requireExecuteError(t, result, "conflict", "")
	require.Contains(t, mcptest.StructuredMap(t, result)["message"], "definition differs")
	require.Equal(t, leafAttempt, requireAttemptID(t, readRun(t, session, name, runID, leafIDs[0])))
	assertCounts(leafIDs[0], 2, 2, 1)

	result = callExecute(t, session, retry)
	require.False(t, result.IsError, "%+v", result.StructuredContent)
	retried = mcptest.StructuredMap(t, result)
	require.Equal(t, true, retried["completed"])
	require.Equal(t, "succeeded", retried["statusLabel"])
	assertCounts(leafIDs[0], 3, 3, 2)
	assertCounts(leafIDs[1], 1, 1, 1)
}

func TestExecuteBuildRetryPreview(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	const buildName = "mcp_retry_build"
	server.CreateDAG(t, buildName, `type: build
steps:
  - name: build
    run: echo build
  - name: publish
    depends: [build]
    run: echo publish
`)
	const parentName = "mcp_retry_build_parent"
	server.CreateDAG(t, parentName, `steps:
  - name: invoke
    action: dag.run
    with:
      dag: `+buildName+`
`)
	session := server.Connect(t, "")
	for _, name := range []string{buildName, parentName} {
		t.Run(name, func(t *testing.T) {
			runID := server.StartDAG(t, name)
			server.WaitForDAGRunStatus(t, name, runID, api.StatusSuccess)
			args := map[string]any{"action": "retry", "name": name, "dagRunId": runID, "stepName": "build", "dryRun": true}
			if name == parentName {
				runs, ok := readStep(t, readRun(t, session, name, runID, ""), "invoke")["subRuns"].([]any)
				require.True(t, ok)
				require.Len(t, runs, 1)
				args["subDAGRunId"] = runs[0].(map[string]any)["dagRunId"]
			}
			result := callExecute(t, session, args)
			require.False(t, result.IsError, "%+v", result.StructuredContent)
			plan := mcptest.StructuredMap(t, result)["retryPlan"].([]any)
			require.Equal(t, []any{"build"}, plan[len(plan)-1].(map[string]any)["rerunSteps"])
			args["includeDownstream"] = true
			result = callExecute(t, session, args)
			requireExecuteError(t, result, "invalid_tool_input", "")
			require.Contains(t, mcptest.StructuredMap(t, result)["message"], "build DAG")
		})
	}
}

// Refused decisions leave the waiting run untouched, so the cases share one run.
func TestExecuteDecisionErrors(t *testing.T) {
	t.Parallel()
	const dagName = "mcp_execute_decision_errors"

	server := mcptest.NewServer(t)
	dagRunID := server.CreateWaitingRun(t, dagName)
	session := server.Connect(t, "")

	tests := []struct {
		name      string
		arguments map[string]any
		code      string
		field     string
	}{
		{
			name:      "human task cannot be rejected",
			arguments: map[string]any{"action": "reject", "stepName": "release_review"},
			code:      "invalid_tool_input",
			field:     "action",
		},
		{
			name:      "step not waiting",
			arguments: map[string]any{"action": "approve", "stepName": "record_release"},
			code:      "conflict",
		},
		{
			name:      "unknown step",
			arguments: map[string]any{"action": "approve", "stepName": "no_such_step"},
			code:      "resource_not_found",
		},
		{
			name:      "stale attempt",
			arguments: map[string]any{"action": "approve", "stepName": "deploy_gate", "inputs": map[string]any{"ticket": "CHG-1"}, "attemptId": "stale"},
			code:      "conflict",
		},
		{
			name:      "other iteration of an approval",
			arguments: map[string]any{"action": "approve", "stepName": "deploy_gate", "inputs": map[string]any{"ticket": "CHG-1"}, "expectedIteration": 1},
			code:      "conflict",
		},
		{
			name:      "other iteration of a human task",
			arguments: map[string]any{"action": "approve", "stepName": "release_review", "inputs": map[string]any{"environment": "production"}, "expectedIteration": 1},
			code:      "conflict",
		},
		{
			name:      "missing required approval input",
			arguments: map[string]any{"action": "approve", "stepName": "deploy_gate"},
			code:      "invalid_tool_input",
		},
		{
			name:      "non-string approval input",
			arguments: map[string]any{"action": "approve", "stepName": "deploy_gate", "inputs": map[string]any{"ticket": 7}},
			code:      "invalid_tool_input",
			field:     "inputs",
		},
		{
			name:      "human task form refuses input",
			arguments: map[string]any{"action": "approve", "stepName": "release_review", "inputs": map[string]any{"environment": "moon"}},
			code:      "invalid_tool_input",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.arguments["name"] = dagName
			tt.arguments["dagRunId"] = dagRunID
			requireExecuteError(t, callExecute(t, session, tt.arguments), tt.code, tt.field)
		})
	}

	run := readRun(t, session, dagName, dagRunID, "")
	require.Equal(t, "waiting", run["statusLabel"])
	require.Equal(t, "waiting", readStep(t, run, "release_review")["statusLabel"])
	require.Equal(t, "waiting", readStep(t, run, "deploy_gate")["statusLabel"])

	result := callExecute(t, session, map[string]any{
		"action":   "approve",
		"name":     dagName,
		"dagRunId": "no-such-run",
		"stepName": "deploy_gate",
	})
	requireExecuteError(t, result, "resource_not_found", "")
}

// The backfill actions plan, submit, and cancel a backfill of past slots.
func TestExecuteBackfill(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_backfill", `schedule: "0 2 * * *"
steps:
  - name: main
    run: "echo done"
`)
	session := server.Connect(t, "")

	dry := callExecute(t, session, map[string]any{
		"action": "backfill",
		"name":   "mcp_backfill",
		"from":   "2025-10-01T00:00:00Z",
		"to":     "2025-10-03T23:00:00Z",
		"dryRun": true,
	})
	require.False(t, dry.IsError)
	plan, ok := mcptest.StructuredMap(t, dry)["plan"].(map[string]any)
	require.True(t, ok)
	slots, ok := plan["slots"].([]any)
	require.True(t, ok)
	require.Len(t, slots, 3)
	revision, ok := plan["revision"].(string)
	require.True(t, ok)

	submitted := callExecute(t, session, map[string]any{
		"action":   "backfill",
		"name":     "mcp_backfill",
		"from":     "2025-10-01T00:00:00Z",
		"to":       "2025-10-03T23:00:00Z",
		"revision": revision,
	})
	require.False(t, submitted.IsError)
	output := mcptest.StructuredMap(t, submitted)
	backfillID, ok := output["backfillId"].(string)
	require.True(t, ok)
	require.Len(t, backfillID, 8)
	assert.Equal(t, "dag", output["targetType"])
	assert.Equal(t, "", output["dagRunId"])
	assert.NotEmpty(t, output["references"])

	// A backfill is changed only through the DAG it belongs to.
	server.CreateDAG(t, "mcp_other", `schedule: "0 2 * * *"
steps:
  - name: main
    run: "echo done"
`)
	requireExecuteError(t, callExecute(t, session, map[string]any{
		"action":     "backfill_cancel",
		"name":       "mcp_other",
		"backfillId": backfillID,
	}), "invalid_tool_input", "backfillId")

	stale := callExecute(t, session, map[string]any{
		"action":   "backfill",
		"name":     "mcp_backfill",
		"from":     "2025-10-01T00:00:00Z",
		"rerun":    "all",
		"revision": "stale",
	})
	requireExecuteError(t, stale, "conflict", "")

	cancelled := callExecute(t, session, map[string]any{
		"action":     "backfill_cancel",
		"name":       "mcp_backfill",
		"backfillId": backfillID,
	})
	require.False(t, cancelled.IsError)
	backfill, ok := mcptest.StructuredMap(t, cancelled)["backfill"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "cancelled", backfill["status"])
}

func TestExecuteBackfillInputErrors(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")

	requireExecuteError(t, callExecute(t, session, map[string]any{
		"action": "backfill_cancel",
		"name":   "mcp_backfill",
	}), "invalid_tool_input", "backfillId")
	requireExecuteError(t, callExecute(t, session, map[string]any{
		"action": "start",
		"name":   "mcp_backfill",
		"from":   "2025-10-01",
	}), "invalid_tool_input", "from")
	requireExecuteError(t, callExecute(t, session, map[string]any{
		"action":   "backfill",
		"name":     "mcp_backfill",
		"from":     "2025-10-01",
		"dagRunId": "run-1",
	}), "invalid_tool_input", "dagRunId")
}

// An install that cannot upgrade itself, as one that no service restarts,
// says why through dagu_read, and dagu_execute refuses with that reason.
func TestExecuteUpgradeUnavailable(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")

	read, err := session.CallTool(mcptest.Context(t), &mcpsdk.CallToolParams{
		Name:      "dagu_read",
		Arguments: map[string]any{"target": "upgrade"},
	})
	require.NoError(t, err)
	require.False(t, read.IsError)
	data, ok := mcptest.StructuredMap(t, read)["data"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, false, data["available"])
	require.NotEmpty(t, data["currentVersion"])
	reason, _ := data["unavailableReason"].(string)
	require.NotEmpty(t, reason)

	result := callExecute(t, session, map[string]any{"action": "upgrade"})
	requireExecuteError(t, result, "conflict", "")
	require.Contains(t, mcptest.StructuredMap(t, result)["message"], reason)
}

// On a server that is not connected to Dagu Cloud, a setup says so, and a test
// fails. A viewer can read the setup, and cannot test.
func TestExecuteIdentityNotConnected(t *testing.T) {
	t.Parallel()
	const spec = "identity: {aws: \"arn:aws:iam::111122223333:role/etl\"}\nsteps:\n  - run: \"true\"\n"
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "etl", spec)
	open := server.Connect(t, "")
	withAuth := mcptest.NewAuthServer(t, func(cfg *config.Config) {
		require.NoError(t, os.MkdirAll(cfg.Paths.DAGsDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.DAGsDir, "etl.yaml"), []byte(spec), 0o600))
	})
	viewer := withAuth.Connect(t, withAuth.CreateAPIKey(t, "viewer", api.CreateAPIKeyRequestAllowedSurfacesMcp))

	for _, session := range []*mcpsdk.ClientSession{open, viewer} {
		result := callExecute(t, session, map[string]any{"action": "setup_identity", "name": "etl"})
		require.False(t, result.IsError)
		setup, ok := mcptest.StructuredMap(t, result)["setup"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "not_connected", setup["errorCode"])
		require.Contains(t, setup["subject"], ":dag:etl")
		require.NotContains(t, setup, "cli")
	}

	test := map[string]any{"action": "test_identity", "name": "etl"}
	failed := callExecute(t, open, test)
	requireExecuteError(t, failed, "conflict", "")
	require.Contains(t, mcptest.StructuredMap(t, failed)["message"], "not connected to Dagu Cloud")
	requireExecuteError(t, callExecute(t, viewer, test), "unauthorized", "")
}
