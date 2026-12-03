// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// The step selection, supplied outputs, and step reuse of the start APIs.
// The cases share one server; each uses a DAG of its own.
func TestAPIStartSteps(t *testing.T) {
	parallelUnlessWindows(t)
	server := test.SetupServer(t)

	t.Run("OutputsFromRun", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_start_steps"
		spec := startStepsSpec(dagName)
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		sourceRunID := "source-start-steps"
		server.Client().Post(
			fmt.Sprintf("/api/v1/dags/%s/start", dagName),
			api.ExecuteDAGJSONRequestBody{DagRunId: &sourceRunID},
		).ExpectStatus(http.StatusOK).Send(t)
		waitForEditRetryStoredStatus(t, server, dagName, sourceRunID, ir.Succeeded)

		runID := "only-consume"
		resp := server.Client().Post(
			fmt.Sprintf("/api/v1/dags/%s/start", dagName),
			api.ExecuteDAGJSONRequestBody{
				DagRunId:         &runID,
				Steps:            &[]string{"consume"},
				OutputsFromRunId: &sourceRunID,
			},
		).ExpectStatus(http.StatusOK).Send(t)
		var body api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &body)
		require.Equal(t, api.DAGRunId(runID), body.DagRunId)

		status := waitForEditRetryStoredStatus(t, server, dagName, runID, ir.Succeeded)
		require.Equal(t, ir.TriggerTypeManual, status.TriggerType)
		require.Len(t, status.Nodes, 3)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[1].Status)
		require.Equal(t, ir.NodeSkipped, status.Nodes[2].Status)
		consumed, ok := status.Nodes[1].OutputVariables.Load("CONSUMED")
		require.True(t, ok)
		require.Equal(t, "CONSUMED=from-source", consumed)
	})

	// Supplied outputs stand in for a skipped step without any earlier run.
	t.Run("SetsOutputs", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_start_steps_outputs"
		spec := startStepsSpec(dagName)
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		runID := "only-consume-given"
		server.Client().Post(
			fmt.Sprintf("/api/v1/dags/%s/start", dagName),
			api.ExecuteDAGJSONRequestBody{
				DagRunId: &runID,
				Steps:    &[]string{"consume"},
				Outputs:  &map[string]map[string]string{"build": {"RESULT": "given"}},
			},
		).ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dagName, runID, ir.Succeeded)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[1].Status)
		consumed, ok := status.Nodes[1].OutputVariables.Load("CONSUMED")
		require.True(t, ok)
		require.Equal(t, "CONSUMED=given", consumed)
	})

	t.Run("FromSpec", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_start_steps_inline"

		runID := "only-notify"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec:     startStepsSpec(dagName),
			DagRunId: &runID,
			Steps:    &[]string{"notify"},
		}).ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dagName, runID, ir.Succeeded)
		require.Len(t, status.Nodes, 3)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)
		require.Equal(t, ir.NodeSkipped, status.Nodes[1].Status)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[2].Status)
	})

	// A run that reuses an earlier one runs only the steps whose definition
	// changed, and the steps after them; the others carry their outputs. The
	// same definition again runs every step.
	t.Run("ReusesUnchangedSteps", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_reuse_unchanged"

		first := "reuse-first"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec:     startStepsSpec(dagName),
			DagRunId: &first,
		}).ExpectStatus(http.StatusOK).Send(t)
		waitForEditRetryStoredStatus(t, server, dagName, first, ir.Succeeded)

		// Only the last step changes, so the two before it are reused.
		changed := strings.Replace(startStepsSpec(dagName), "  - name: notify\n", "  - name: notify\n    description: tells the team\n", 1)
		second := "reuse-second"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec:      changed,
			DagRunId:  &second,
			ReuseFrom: &first,
		}).ExpectStatus(http.StatusOK).Send(t)
		status := waitForEditRetryStoredStatus(t, server, dagName, second, ir.Succeeded)
		require.Len(t, status.Nodes, 3)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)
		require.Equal(t, ir.NodeSkipped, status.Nodes[1].Status)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[2].Status)
		consumed, ok := status.Nodes[1].OutputVariables.Load("CONSUMED")
		require.True(t, ok, "a reused step carries its outputs")
		require.Equal(t, "CONSUMED=from-source", consumed)

		// The run reused before is a source too, and the same definition again
		// runs every step.
		third := "reuse-third"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec:      changed,
			DagRunId:  &third,
			ReuseFrom: &second,
		}).ExpectStatus(http.StatusOK).Send(t)
		status = waitForEditRetryStoredStatus(t, server, dagName, third, ir.Succeeded)
		for _, node := range status.Nodes {
			require.Equal(t, ir.NodeSucceeded, node.Status, "step %s", node.Step.Name)
		}
	})

	// Runs given the same parameters reuse each other's steps; other
	// parameters run every step.
	t.Run("ReusesStepsOfTheSameParameters", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_reuse_params"
		spec := "params:\n  - LIMIT: 10\n" + startStepsSpec(dagName)
		limit := func(value string) *string {
			params := `{"LIMIT":"` + value + `"}`
			return &params
		}

		first := "params-first"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec: spec, DagRunId: &first, Params: limit("20"),
		}).ExpectStatus(http.StatusOK).Send(t)
		waitForEditRetryStoredStatus(t, server, dagName, first, ir.Succeeded)

		changed := strings.Replace(spec, "  - name: notify\n", "  - name: notify\n    description: tells the team\n", 1)
		same := "params-same"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec: changed, DagRunId: &same, Params: limit("20"), ReuseFrom: &first,
		}).ExpectStatus(http.StatusOK).Send(t)
		status := waitForEditRetryStoredStatus(t, server, dagName, same, ir.Succeeded)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status, "the same parameters reuse the step")

		other := "params-other"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
			Spec: changed, DagRunId: &other, Params: limit("30"), ReuseFrom: &first,
		}).ExpectStatus(http.StatusOK).Send(t)
		status = waitForEditRetryStoredStatus(t, server, dagName, other, ir.Succeeded)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status, "other parameters run the step")
	})

	t.Run("Rejects", func(t *testing.T) {
		parallelUnlessWindows(t)
		dagName := "intg_start_steps_rejects"
		spec := startStepsSpec(dagName)
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName,
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		source := "source"
		for _, tt := range []struct {
			name string
			body api.ExecuteDAGJSONRequestBody
		}{
			{name: "OutputsFromWithoutSteps", body: api.ExecuteDAGJSONRequestBody{OutputsFromRunId: &source}},
			{name: "OutputsWithoutSteps", body: api.ExecuteDAGJSONRequestBody{Outputs: &map[string]map[string]string{"build": {"RESULT": "x"}}}},
			{name: "EmptySteps", body: api.ExecuteDAGJSONRequestBody{Steps: &[]string{}}},
			{name: "UnknownStep", body: api.ExecuteDAGJSONRequestBody{Steps: &[]string{"missing"}}},
			{name: "ReuseFromWithSteps", body: api.ExecuteDAGJSONRequestBody{ReuseFrom: &source, Steps: &[]string{"build"}}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				server.Client().Post(
					fmt.Sprintf("/api/v1/dags/%s/start", dagName),
					tt.body,
				).ExpectStatus(http.StatusBadRequest).Send(t)
			})
		}
	})
}

// startStepsSpec is a three-step chain; consume echoes the output build
// publishes, so a carried output shows up in consume's own output.
func startStepsSpec(dagName string) string {
	return fmt.Sprintf(`name: %s
type: graph
steps:
  - name: build
    run: %s
    output: RESULT
  - name: consume
    run: %s
    output: CONSUMED
    depends:
      - build
  - name: notify
    run: %s
    depends:
      - consume
`, dagName, editRetryEchoResultCommand(), editRetryEchoConsumedCommand(), editRetryEchoDoneCommand())
}
