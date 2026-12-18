// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestRestoreNestedStep(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dir := t.TempDir()
	marker := func(file, value string) string {
		path := filepath.Join(dir, file)
		return test.ForOS(
			fmt.Sprintf("printf '%%s\\n' %s >> %s", test.PosixQuote(value), test.PosixQuote(path)),
			fmt.Sprintf("[System.IO.File]::AppendAllText(%s, %s + \"\x60n\")", test.PowerShellQuote(path), test.PowerShellQuote(value)),
		)
	}
	leafPath := filepath.Join(dir, "leaf")
	leafCommand := test.ForOS(
		fmt.Sprintf("printf '%%s\\n' \"$RECOVERED\" >> %s", test.PosixQuote(leafPath)),
		fmt.Sprintf("[System.IO.File]::AppendAllText(%s, $env:RECOVERED + \"\x60n\")", test.PowerShellQuote(leafPath)),
	)
	const name = "restore_nested"
	spec := fmt.Sprintf(`type: graph
steps:
  - name: unrelated
    run: |
%s
  - id: middle
    action: dag.run
    with:
      dag: restore_middle
  - name: root-after
    depends: [middle]
    env:
      RECOVERED: ${steps.middle.outputs.recovered}
    run: |
%s
---
name: restore_middle
retry_policy: {limit: 2, interval_sec: 60}
outputs:
  recovered: ${steps.publish.outputs.recovered}
type: graph
steps:
  - id: leaf
    action: dag.run
    with:
      dag: restore_leaf
  - name: middle-after
    depends: [leaf]
    env:
      RECOVERED: ${steps.leaf.outputs.recovered}
    run: |
%s
  - id: publish
    depends: [middle-after]
    action: outputs.write
    with:
      values:
        recovered: ${steps.leaf.outputs.recovered}
---
name: restore_leaf
retry_policy: {limit: 2, interval_sec: 60}
outputs:
  recovered: ${steps.publish.outputs.recovered}
type: graph
steps:
  - name: broken
    run: exit 1
    output: RECOVERED
  - name: leaf-after
    depends: [broken]
    run: |
%s
  - id: publish
    depends: [leaf-after]
    action: outputs.write
    with:
      values:
        recovered: ${env.RECOVERED}
`, indentCommandBlock(marker("unrelated", "once"), 6),
		indentCommandBlock(outputRestoreMarker(dir, "root"), 6),
		indentCommandBlock(outputRestoreMarker(dir, "middle"), 6),
		indentCommandBlock(leafCommand, 6))
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	root := ir.NewDAGRunRef(name, started.DagRunId)
	rootFailed := waitForStoredDAGRunStatus(t, server, name, root.ID, 10*time.Second,
		func(s *ir.DAGRunStatus) bool { return s.Status == ir.Failed })
	middleID := requireNodeByName(t, rootFailed, "middle").SubRuns[0].DAGRunID
	middle := waitForStoredSubDAGRunStatus(t, server, root, middleID, 10*time.Second,
		func(s *ir.DAGRunStatus) bool { return s.Status == ir.Failed })
	leafID := requireNodeByName(t, middle, "leaf").SubRuns[0].DAGRunID
	leafFailed := waitForStoredSubDAGRunStatus(t, server, root, leafID, 10*time.Second,
		func(s *ir.DAGRunStatus) bool { return s.Status == ir.Failed })
	url := fmt.Sprintf("/api/v1/dag-runs/%s/latest/sub-dag-runs/%s/steps/broken/restore", name, leafID)
	body := map[string]any{"attemptId": "stale", "rootAttemptId": rootFailed.AttemptID, "reason": "Reconciled externally", "outputs": map[string]string{"RECOVERED": "recovered"}}
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	body["attemptId"] = leafFailed.AttemptID
	body["rootAttemptId"] = "stale"
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	body["rootAttemptId"] = rootFailed.AttemptID
	body["outputs"] = map[string]string{"OTHER": "invalid"}
	server.Client().Post(url, body).ExpectStatus(http.StatusBadRequest).Send(t)
	body["outputs"] = map[string]string{"RECOVERED": "recovered"}
	server.Client().Post(url, body).ExpectStatus(http.StatusOK).Send(t)
	restored := waitForStoredSubDAGRunStatus(t, server, root, leafID, 10*time.Second,
		func(s *ir.DAGRunStatus) bool { return hasNodeWithStatus(s, "broken", ir.NodeSucceeded) })
	require.Equal(t, ir.Failed, restored.Status)
	require.Equal(t, leafFailed.AttemptID, restored.AttemptID)
	record := requireNodeByName(t, restored, "broken").Restoration
	require.NotNil(t, record)
	require.Equal(t, "Reconciled externally", record.Reason)
	server.Client().Post(url, body).ExpectStatus(http.StatusOK).Send(t)
	body["outputs"] = map[string]string{"RECOVERED": "different"}
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	body["outputs"] = map[string]string{"RECOVERED": "recovered"}
	body["resume"] = true
	var response api.RestoreStepResponse
	server.Client().Post(url, body).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &response)
	require.True(t, response.Resumed)
	require.Equal(t, leafID, response.DagRunId)
	complete := waitForStoredDAGRunStatus(t, server, name, root.ID, 15*time.Second,
		func(s *ir.DAGRunStatus) bool { return s.Status == ir.Succeeded })
	require.NotEqual(t, rootFailed.AttemptID, complete.AttemptID)
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	body["rootAttemptId"] = complete.AttemptID
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	leafComplete := waitForStoredSubDAGRunStatus(t, server, root, leafID, 10*time.Second,
		func(s *ir.DAGRunStatus) bool { return s.Status == ir.Succeeded })
	require.NotEqual(t, leafFailed.AttemptID, leafComplete.AttemptID)
	require.Equal(t, record, requireNodeByName(t, leafComplete, "broken").Restoration)
	body["attemptId"] = leafComplete.AttemptID
	server.Client().Post(url, body).ExpectStatus(http.StatusConflict).Send(t)
	require.Equal(t, "once\n", readChildResumeMarker(t, filepath.Join(dir, "unrelated")))
	require.Equal(t, "recovered\n", readChildResumeMarker(t, filepath.Join(dir, "leaf")))
	require.Equal(t, "recovered\n", readChildResumeMarker(t, filepath.Join(dir, "middle")))
	require.Equal(t, "recovered\n", readChildResumeMarker(t, filepath.Join(dir, "root")))
}

func outputRestoreMarker(dir, file string) string {
	path := filepath.Join(dir, file)
	return test.ForOS(
		fmt.Sprintf("printf '%%s\n' \"$RECOVERED\" >> %s", test.PosixQuote(path)),
		fmt.Sprintf("[System.IO.File]::AppendAllText(%s, $env:RECOVERED + \"\x60n\")", test.PowerShellQuote(path)),
	)
}

func TestRestoreOutputContract(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	for _, tc := range []struct {
		name, spec     string
		invalid, valid map[string]any
	}{
		{
			name:    "schema",
			spec:    "    output_schema:\n      type: object\n      required: [artifact]\n      properties:\n        artifact: {type: string}\n",
			invalid: map[string]any{"stdout": `{"artifact": 5}`},
			valid:   map[string]any{"stdout": `{"artifact": "replacement"}`},
		},
		{
			name:    "plain",
			spec:    "    output: RECOVERED\n",
			invalid: map[string]any{"outputs": map[string]string{"wrong": "discarded"}},
			valid:   map[string]any{"outputs": map[string]string{"RECOVERED": "replacement"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "restore_" + tc.name
			run, url := startFailedRestoration(t, server, name, "steps:\n  - name: broken\n    run: exit 1\n"+tc.spec)
			tc.invalid["attemptId"], tc.invalid["reason"] = run.AttemptID, "Verified replacement"
			tc.valid["attemptId"], tc.valid["reason"] = run.AttemptID, "Verified replacement"
			server.Client().Post(url+"/steps/broken/restore", tc.invalid).ExpectStatus(http.StatusBadRequest).Send(t)
			server.Client().Post("/api/v1/dag-runs/"+name+"/latest/steps/broken/restore", tc.valid).ExpectStatus(http.StatusOK).Send(t)
			if tc.name == "plain" {
				var result api.GetDAGRunOutputs200JSONResponse
				server.Client().Get(url+"/outputs").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &result)
				require.Equal(t, "replacement", result.Outputs["recovered"])
				require.Equal(t, run.AttemptID, result.Metadata.AttemptId)
			} else {
				var result api.StepOutputs
				server.Client().Get(url+"/steps/broken/outputs").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &result)
				require.Len(t, result.Outputs, 1)
				require.Equal(t, "artifact", result.Outputs[0].Name)
				require.Equal(t, "replacement", result.Outputs[0].Value)
			}
		})
	}
}

func TestRestoreMaskedOutput(t *testing.T) {
	t.Parallel()
	const secret = "synthetic-fixture-37"
	server := test.SetupServer(t)
	filename := filepath.ToSlash(filepath.Join(t.TempDir(), "fixture"))
	require.NoError(t, os.WriteFile(filename, []byte(secret), 0600))
	spec := fmt.Sprintf(`secrets:
  - name: FIXTURE
    provider: file
    key: %q
steps:
  - name: broken
    run: |
%s
    output: RECOVERED
`, filename, indentCommandBlock(test.ForOS("echo \"$FIXTURE\"; exit 1", "echo $env:FIXTURE; exit 1"), 6))
	run, url := startFailedRestoration(t, server, "restore_masked", spec)
	require.NotNil(t, run.Nodes[0].MaskedOutputs)
	body := map[string]any{
		"attemptId": run.AttemptID, "reason": "Synthetic replacement",
		"outputs": map[string]string{"RECOVERED": secret},
	}
	server.Client().Post(url+"/steps/broken/restore", body).ExpectStatus(http.StatusBadRequest).Send(t)
	var result api.StepOutputs
	server.Client().Get(url+"/steps/broken/outputs").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &result)
	require.Equal(t, api.NodeStatus(ir.NodeFailed), result.Status)
	require.NotContains(t, fmt.Sprintf("%+v", result.OutputVariable), secret)
}

func startFailedRestoration(t *testing.T, server test.Server, name, spec string) (*ir.DAGRunStatus, string) {
	t.Helper()
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	run := waitForStoredDAGRunStatus(t, server, name, started.DagRunId, 10*time.Second,
		func(status *ir.DAGRunStatus) bool { return status.Status == ir.Failed })
	return run, "/api/v1/dag-runs/" + name + "/" + started.DagRunId
}

func TestRestoreParallelChildPreservesSuccessfulSibling(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	marker := filepath.Join(t.TempDir(), "sibling")
	command := test.ForOS(
		fmt.Sprintf("if [ \"$CHILD\" = failing ]; then exit 1; fi; echo once >> %s", test.PosixQuote(marker)),
		fmt.Sprintf("if ($env:CHILD -eq 'failing') { exit 1 }; [System.IO.File]::AppendAllText(%s, \"once\x60n\")", test.PowerShellQuote(marker)),
	)
	root := startChildResumeDAG(t, server, "restore_parallel", fmt.Sprintf(`type: graph
steps:
  - name: fan-out
    action: dag.run
    with:
      dag: restore_parallel_child
      params: "CHILD=${ITEM}"
    parallel:
      items: [failing, successful]
  - name: downstream
    depends: [fan-out]
    run: "exit 0"
---
name: restore_parallel_child
params: [CHILD]
steps:
  - name: work
    run: |
%s
`, indentCommandBlock(command, 6)))
	failed := waitForStoredDAGRunStatus(t, server, root.Name, root.ID, 15*time.Second,
		func(status *ir.DAGRunStatus) bool { return status.Status == ir.Failed })
	calls := requireNodeByName(t, failed, "fan-out").SubRuns
	require.Len(t, calls, 2)
	var broken, successful *ir.DAGRunStatus
	for _, call := range calls {
		child := waitForStoredSubDAGRunStatus(t, server, root, call.DAGRunID, 10*time.Second,
			func(status *ir.DAGRunStatus) bool { return status.Status.IsTerminal() })
		if child.Status == ir.Failed {
			broken = child
		} else {
			require.Equal(t, ir.Succeeded, child.Status)
			successful = child
		}
	}
	require.NotNil(t, broken)
	require.NotNil(t, successful)
	url := fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/work/restore", root.Name, root.ID, broken.DAGRunID)
	server.Client().Post(url, map[string]any{
		"attemptId": broken.AttemptID, "rootAttemptId": failed.AttemptID, "reason": "Externally verified", "resume": true,
	}).ExpectStatus(http.StatusOK).Send(t)
	resumed := waitForStoredDAGRunStatus(t, server, root.Name, root.ID, 20*time.Second,
		func(status *ir.DAGRunStatus) bool { return status.Status == ir.Succeeded })
	require.Equal(t, ir.NodeSucceeded, requireNodeByName(t, resumed, "downstream").Status)
	after := waitForStoredSubDAGRunStatus(t, server, root, successful.DAGRunID, 10*time.Second,
		func(status *ir.DAGRunStatus) bool { return status.Status == ir.Succeeded })
	require.Equal(t, successful.AttemptID, after.AttemptID)
	require.Equal(t, "once\n", readChildResumeMarker(t, marker))
}
