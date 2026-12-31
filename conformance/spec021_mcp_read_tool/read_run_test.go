// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec021_mcp_read_tool_test

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestReadRunTargets(t *testing.T) {
	t.Parallel()
	fixture := newReadFixture(t)

	t.Run("runs target", func(t *testing.T) {
		result := callRead(t, fixture.session, map[string]any{
			"target": "runs",
			"query":  "name=" + fixture.dagName + "&limit=20&status=4",
		})
		output := requireReadSuccess(t, result, "runs", "", "", "")
		item := requireItem(t, requireItems(t, requireData(t, output)), "dagRunId", fixture.dagRunID)
		requireRunListItem(t, item, fixture.dagName, fixture.dagRunID)
	})

	t.Run("run target", func(t *testing.T) {
		result := callRead(t, fixture.session, map[string]any{
			"target":   "run",
			"name":     fixture.dagName,
			"dagRunId": fixture.dagRunID,
		})
		output := requireReadSuccess(t, result, "run", runURI(fixture.dagName, fixture.dagRunID), "dag_run", "application/json")
		requireRunData(t, requireData(t, output), fixture.dagName, fixture.dagRunID)
	})

	t.Run("run_logs target", func(t *testing.T) {
		query := "tail=100"
		result := callRead(t, fixture.session, map[string]any{
			"target":   "run_logs",
			"name":     fixture.dagName,
			"dagRunId": fixture.dagRunID,
			"query":    query,
		})
		output := requireReadSuccess(t, result, "run_logs", runLogsURI(fixture.dagName, fixture.dagRunID, query), "dag_run_logs", "application/json")
		requireRunLogsData(t, requireData(t, output))
	})
}

// Spec 021: a run and its steps carry RFC 3339 times with millisecond
// precision, and a very fast step never finishes before it starts.
func TestReadRunTimesHaveMilliseconds(t *testing.T) {
	t.Parallel()
	fixture := newReadFixture(t)
	result := callRead(t, fixture.session, map[string]any{
		"target":   "run",
		"name":     fixture.dagName,
		"dagRunId": fixture.dagRunID,
	})
	output := requireReadSuccess(t, result, "run", runURI(fixture.dagName, fixture.dagRunID), "dag_run", "application/json")
	data := requireData(t, output)

	withMillis := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}(Z|[+-]\d{2}:\d{2})$`)
	requirePair := func(holder map[string]any) {
		t.Helper()
		startedAt := requireString(t, holder, "startedAt")
		finishedAt := requireString(t, holder, "finishedAt")
		require.Regexp(t, withMillis, startedAt)
		require.Regexp(t, withMillis, finishedAt)
		started, err := time.Parse(time.RFC3339, startedAt)
		require.NoError(t, err)
		finished, err := time.Parse(time.RFC3339, finishedAt)
		require.NoError(t, err)
		require.False(t, finished.Before(started), "%s is before %s", finishedAt, startedAt)
	}

	requirePair(data)
	steps, ok := data["steps"].([]any)
	require.True(t, ok)
	requirePair(requireItem(t, steps, "name", "main"))
}

func TestReadStepLogQueries(t *testing.T) {
	t.Parallel()
	fixture := newReadFixture(t)

	callStepLog := func(t *testing.T, query string) map[string]any {
		t.Helper()
		arguments := map[string]any{
			"target":   "step_log",
			"name":     fixture.dagName,
			"dagRunId": fixture.dagRunID,
			"stepName": "main",
		}
		if query != "" {
			arguments["query"] = query
		}
		result := callRead(t, fixture.session, arguments)
		require.False(t, result.IsError)
		output := mcptest.StructuredMap(t, result)
		require.Equal(t, "step_log", output["target"])
		return requireData(t, output)
	}

	t.Run("default returns stdout", func(t *testing.T) {
		data := callStepLog(t, "")
		require.Contains(t, requireString(t, data, "stdoutContent"), fixture.dagName)
		requireBool(t, data, "isEstimate")
	})

	t.Run("tail bounds returned lines", func(t *testing.T) {
		data := callStepLog(t, "tail=1")
		require.Contains(t, requireString(t, data, "stdoutContent"), fixture.dagName)
		requireNumber(t, data, "lineCount")
	})

	t.Run("stream selects stderr only", func(t *testing.T) {
		data := callStepLog(t, "stream=stderr")
		require.Empty(t, data["stdoutContent"])
	})

	t.Run("unknown parameter is rejected", func(t *testing.T) {
		result := callRead(t, fixture.session, map[string]any{
			"target":   "step_log",
			"name":     fixture.dagName,
			"dagRunId": fixture.dagRunID,
			"stepName": "main",
			"query":    "unknown=1",
		})
		requireReadError(t, result, "invalid_tool_input")
	})
}

func TestReadSubRunDrillDown(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_sub_parent", `steps:
  - name: call-child
    action: dag.run
    with:
      dag: child

---
name: child
steps:
  - name: boom
    run: "exit 1"
`)
	dagRunID := server.StartDAG(t, "mcp_sub_parent")
	server.WaitForDAGRunStatus(t, "mcp_sub_parent", dagRunID, api.StatusFailed)
	session := server.Connect(t, "")

	// The parent run identifies the failing child run.
	result := callRead(t, session, map[string]any{
		"target":   "run",
		"name":     "mcp_sub_parent",
		"dagRunId": dagRunID,
	})
	require.False(t, result.IsError)
	parent := requireData(t, mcptest.StructuredMap(t, result))
	parentStep := requireItem(t, parent["steps"].([]any), "name", "call-child")
	require.NotEmpty(t, parentStep["error"])
	subRun := requireFirstSubRun(t, parentStep)
	subRunID := requireString(t, subRun, "dagRunId")
	subURI := runURI("mcp_sub_parent", dagRunID) + "/sub/" + subRunID
	requireURIEqual(t, subURI, requireString(t, subRun, "uri"))

	// The child run carries its own step statuses and error message.
	requireChildRun := func(t *testing.T, result *mcpsdk.CallToolResult) {
		t.Helper()
		require.False(t, result.IsError)
		output := mcptest.StructuredMap(t, result)
		require.Equal(t, "run", output["target"])
		requireURIEqual(t, subURI, requireString(t, output, "uri"))
		child := requireData(t, output)
		require.Equal(t, "child", child["name"])
		require.Equal(t, subRunID, child["dagRunId"])
		childStep := requireItem(t, child["steps"].([]any), "name", "boom")
		require.NotEmpty(t, childStep["error"])
		requireURIEqual(t, subURI+"/steps/boom/logs", requireString(t, childStep, "logUri"))
	}
	requireChildRun(t, callRead(t, session, map[string]any{
		"target":   "run",
		"name":     "mcp_sub_parent",
		"dagRunId": dagRunID,
		"subRunId": subRunID,
	}))
	requireChildRun(t, callRead(t, session, map[string]any{"uri": subURI}))

	// The child step log resolves through the same sub addressing.
	logResult := callRead(t, session, map[string]any{
		"target":   "step_log",
		"name":     "mcp_sub_parent",
		"dagRunId": dagRunID,
		"subRunId": subRunID,
		"stepName": "boom",
	})
	require.False(t, logResult.IsError)
	logData := requireData(t, mcptest.StructuredMap(t, logResult))
	requireNumber(t, logData, "lineCount")
}

func TestReadRunURIMode(t *testing.T) {
	t.Parallel()
	fixture := newReadFixture(t)

	tests := []struct {
		name     string
		uri      string
		target   string
		linkName string
		mimeType string
	}{
		{
			name:     "runs collection",
			uri:      "dagu://runs?name=" + fixture.dagName + "&limit=20&status=4",
			target:   "runs",
			linkName: "dag_runs",
			mimeType: "application/json",
		},
		{
			name:     "run detail",
			uri:      runURI(fixture.dagName, fixture.dagRunID),
			target:   "run",
			linkName: "dag_run",
			mimeType: "application/json",
		},
		{
			name:     "run logs",
			uri:      runLogsURI(fixture.dagName, fixture.dagRunID, "tail=100"),
			target:   "run_logs",
			linkName: "dag_run_logs",
			mimeType: "application/json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := callRead(t, fixture.session, map[string]any{"uri": tt.uri})
			output := requireReadSuccess(t, result, tt.target, tt.uri, tt.linkName, tt.mimeType)
			data := requireData(t, output)
			switch tt.target {
			case "runs":
				item := requireItem(t, requireItems(t, data), "dagRunId", fixture.dagRunID)
				requireRunListItem(t, item, fixture.dagName, fixture.dagRunID)
			case "run":
				requireRunData(t, data, fixture.dagName, fixture.dagRunID)
			case "run_logs":
				requireRunLogsData(t, data)
			}
		})
	}
}

func TestReadRunURIUsesCanonicalNameSegment(t *testing.T) {
	t.Parallel()
	fixture := newDottedDAGReadFixture(t)

	result := callRead(t, fixture.session, map[string]any{
		"target":   "run",
		"name":     fixture.dagName,
		"dagRunId": fixture.dagRunID,
	})
	requireReadSuccess(t, result, "run", runURI(fixture.dagName, fixture.dagRunID), "dag_run", "application/json")
	require.Equal(t, "dagu://runs/mcp.read-contract/"+fixture.dagRunID, runURI(fixture.dagName, fixture.dagRunID))
}

// requireFirstSubRun returns the first entry of a step's subRuns.
func requireFirstSubRun(t *testing.T, step map[string]any) map[string]any {
	t.Helper()
	subRuns, ok := step["subRuns"].([]any)
	require.Truef(t, ok, "step has no subRuns: %v", step)
	require.NotEmpty(t, subRuns)
	subRun, ok := subRuns[0].(map[string]any)
	require.Truef(t, ok, "subRuns[0] is not an object: %v", subRuns[0])
	return subRun
}

func requireRunListItem(t *testing.T, item map[string]any, dagName, dagRunID string) {
	t.Helper()

	require.Equal(t, dagName, item["name"])
	require.Equal(t, dagRunID, item["dagRunId"])
	require.Equal(t, runURI(dagName, dagRunID), item["uri"])
	requireNumber(t, item, "status")
	require.NotEmpty(t, requireString(t, item, "statusLabel"))
	// The fixture run is finished, so both run timestamps must be present.
	require.NotEmpty(t, requireString(t, item, "startedAt"))
	require.NotEmpty(t, requireString(t, item, "finishedAt"))
}

func TestReadRunReportsWaitingSteps(t *testing.T) {
	t.Parallel()
	const dagName = "mcp_read_waiting_steps"

	server := mcptest.NewServer(t)
	dagRunID := server.CreateWaitingRun(t, dagName)
	session := server.Connect(t, "")

	result := callRead(t, session, map[string]any{
		"target":   "run",
		"name":     dagName,
		"dagRunId": dagRunID,
	})
	output := requireReadSuccess(t, result, "run", runURI(dagName, dagRunID), "dag_run", "application/json")
	data := requireData(t, output)

	steps, ok := data["steps"].([]any)
	require.True(t, ok)

	humanTask, ok := requireItem(t, steps, "name", "release_review")["humanTask"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Choose the release target", humanTask["prompt"])
	require.EqualValues(t, 0, humanTask["iteration"])

	form, ok := humanTask["form"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "object", form["type"])
	properties, ok := form["properties"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, properties, "environment")

	approval, ok := requireItem(t, steps, "name", "deploy_gate")["approval"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Approve the deployment", approval["prompt"])
	require.EqualValues(t, 0, approval["iteration"])
	require.Equal(t, []any{"ticket"}, approval["input"])
	require.Equal(t, []any{"ticket"}, approval["required"])

	// A downstream step is not waiting, so it holds the run for nobody.
	downstream := requireItem(t, steps, "name", "record_release")
	require.NotContains(t, downstream, "humanTask")
	require.NotContains(t, downstream, "approval")
}

func requireRunData(t *testing.T, data map[string]any, dagName, dagRunID string) {
	t.Helper()

	require.Equal(t, dagName, data["name"])
	require.Equal(t, dagRunID, data["dagRunId"])
	require.Equal(t, runURI(dagName, dagRunID), data["uri"])
	require.Equal(t, runLogsURI(dagName, dagRunID, ""), data["logsUri"])
	require.NotEmpty(t, requireString(t, data, "attemptId"))
	requireNumber(t, data, "status")
	require.NotEmpty(t, requireString(t, data, "statusLabel"))
	// The fixture run is finished, so both run timestamps must be present.
	require.NotEmpty(t, requireString(t, data, "startedAt"))
	require.NotEmpty(t, requireString(t, data, "finishedAt"))

	steps, ok := data["steps"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, steps)
	step := requireItem(t, steps, "name", "main")
	requireNumber(t, step, "status")
	require.NotEmpty(t, requireString(t, step, "statusLabel"))
	require.Equal(t, runURI(dagName, dagRunID)+"/steps/main/logs", step["logUri"])
}

func requireRunLogsData(t *testing.T, data map[string]any) {
	t.Helper()

	schedulerLog, ok := data["schedulerLog"].(map[string]any)
	require.True(t, ok)
	requireString(t, schedulerLog, "content")
	requireNumber(t, schedulerLog, "lineCount")
	requireNumber(t, schedulerLog, "totalLines")
	requireBool(t, schedulerLog, "hasMore")
	requireBool(t, schedulerLog, "isEstimate")

	stepLogs, ok := data["stepLogs"].([]any)
	require.True(t, ok)
	for _, stepLog := range stepLogs {
		step, ok := stepLog.(map[string]any)
		require.True(t, ok)
		requireString(t, step, "stepName")
		requireNumber(t, step, "status")
		requireString(t, step, "statusLabel")
		requireBool(t, step, "hasStdout")
		requireBool(t, step, "hasStderr")
	}
}

// Spec 021: a run's collected outputs come back with the run, for the root run
// and a sub DAG run, through the read tool and the run resources.
func TestReadRunOutputs(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	server.CreateDAG(t, "mcp_outputs_parent", `steps:
  - name: main
    run: "echo hello"
    output: GREETING
  - name: call-child
    action: dag.run
    with:
      dag: outputs_child

---
name: outputs_child
steps:
  - name: emit
    run: "echo from-child"
    output: CHILD_VALUE
`)
	dagRunID := server.StartDAG(t, "mcp_outputs_parent")
	server.WaitForDAGRunStatus(t, "mcp_outputs_parent", dagRunID, api.StatusSuccess)
	session := server.Connect(t, "")
	ctx := mcptest.Context(t)

	parent := requireData(t, mcptest.StructuredMap(t, callRead(t, session, map[string]any{
		"target":   "run",
		"name":     "mcp_outputs_parent",
		"dagRunId": dagRunID,
	})))
	outputs, ok := parent["outputs"].(map[string]any)
	require.Truef(t, ok, "run has no outputs: %v", parent)
	require.Equal(t, "hello", outputs["greeting"])
	require.NotContains(t, parent, "outputsOmitted")
	require.NotContains(t, parent, "outputsError")

	steps, ok := parent["steps"].([]any)
	require.Truef(t, ok, "run has no steps: %v", parent)
	subRunID := requireString(t, requireFirstSubRun(t, requireItem(t, steps, "name", "call-child")), "dagRunId")
	child := requireData(t, mcptest.StructuredMap(t, callRead(t, session, map[string]any{
		"target":   "run",
		"name":     "mcp_outputs_parent",
		"dagRunId": dagRunID,
		"subRunId": subRunID,
	})))
	require.Equal(t, map[string]any{"childValue": "from-child"}, child["outputs"])

	for uri, want := range map[string]any{
		runURI("mcp_outputs_parent", dagRunID):                      outputs,
		runURI("mcp_outputs_parent", dagRunID) + "/sub/" + subRunID: child["outputs"],
	} {
		read, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
		require.NoError(t, err)
		require.Len(t, read.Contents, 1)
		var resource map[string]any
		require.NoError(t, json.Unmarshal([]byte(read.Contents[0].Text), &resource))
		require.Contains(t, resource, "dagRunDetails")
		require.Equal(t, want, resource["outputs"], uri)
	}
}

// Spec 021: a run without outputs keeps the run detail shape it had before.
func TestReadRunWithoutOutputs(t *testing.T) {
	t.Parallel()
	fixture := newReadFixture(t)
	data := requireData(t, mcptest.StructuredMap(t, callRead(t, fixture.session, map[string]any{
		"target":   "run",
		"name":     fixture.dagName,
		"dagRunId": fixture.dagRunID,
	})))
	require.NotContains(t, data, "outputs")
	require.NotContains(t, data, "outputsOmitted")
	require.NotContains(t, data, "outputsError")
}
