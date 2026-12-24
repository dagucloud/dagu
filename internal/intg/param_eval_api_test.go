// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// The run evaluates a param's eval once, whichever request starts it: the
// server itself runs no eval. Each eval of the test appends a line to a file.
func TestAPIParamEval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	t.Parallel()
	server := test.SetupServer(t)

	t.Run("Start", func(t *testing.T) {
		t.Parallel()
		dag := createEvalDAG(t, server, "intg_eval_start", "")
		runID := "eval-start"
		server.Client().Post("/api/v1/dags/"+dag.name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &runID}).
			ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dag.name, runID, ir.Succeeded)
		require.Equal(t, []string{"stamp=value-1"}, status.ParamsList)
		require.Equal(t, 1, dag.evals(t))
	})

	t.Run("StartFromSpec", func(t *testing.T) {
		t.Parallel()
		dag := newEvalDAG(t, "intg_eval_start_spec", "")
		runID := "eval-start-spec"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: dag.spec, DagRunId: &runID}).
			ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dag.name, runID, ir.Succeeded)
		require.Equal(t, []string{"stamp=value-1"}, status.ParamsList)
		require.Equal(t, 1, dag.evals(t))
	})

	t.Run("StartSteps", func(t *testing.T) {
		t.Parallel()
		dag := createEvalDAG(t, server, "intg_eval_start_steps", "")
		runID := "eval-start-steps"
		steps := []string{"second"}
		server.Client().Post("/api/v1/dags/"+dag.name+"/start-preview", api.PreviewExecuteDAGJSONRequestBody{Steps: steps}).
			ExpectStatus(http.StatusOK).Send(t)
		server.Client().Post("/api/v1/dag-runs/preview", api.PreviewExecuteDAGRunFromSpecJSONRequestBody{Spec: dag.spec, Steps: steps}).
			ExpectStatus(http.StatusOK).Send(t)
		require.Zero(t, dag.evals(t), "a preview starts no run")

		server.Client().Post("/api/v1/dags/"+dag.name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &runID, Steps: &steps}).
			ExpectStatus(http.StatusOK).Send(t)
		status := waitForEditRetryStoredStatus(t, server, dag.name, runID, ir.Succeeded)
		require.Equal(t, []string{"stamp=value-1"}, status.ParamsList)
		require.Equal(t, 1, dag.evals(t))
	})

	// No scheduler runs here, so the queued run does not start.
	t.Run("Enqueue", func(t *testing.T) {
		t.Parallel()
		dag := createEvalDAG(t, server, "intg_eval_enqueue", "")
		runID := "eval-enqueue"
		server.Client().Post("/api/v1/dags/"+dag.name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: &runID}).
			ExpectStatus(http.StatusOK).Send(t)
		specRunID := "eval-enqueue-spec"
		server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: dag.spec, DagRunId: &specRunID}).
			ExpectStatus(http.StatusOK).Send(t)

		for _, id := range []string{runID, specRunID} {
			status := waitForEditRetryStoredStatus(t, server, dag.name, id, ir.Queued)
			require.Empty(t, status.ParamsList, "the param has no value until the run starts")
		}
		require.Zero(t, dag.evals(t))
	})

	// The queue names where the run waits, so the server evaluates the param
	// that it reads, and the run keeps that value.
	t.Run("QueueReadsTheParam", func(t *testing.T) {
		t.Parallel()
		dag := createEvalDAG(t, server, "intg_eval_queue", "queue: q-${params.stamp}\n")
		runID := "eval-queue"
		server.Client().Post("/api/v1/dags/"+dag.name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: &runID}).
			ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dag.name, runID, ir.Queued)
		require.Equal(t, []string{"stamp=value-1"}, status.ParamsList)
		items, err := server.QueueStore.List(server.Context, "q-value-1")
		require.NoError(t, err)
		require.Len(t, items, 1)

		startID := "eval-queue-start"
		server.Client().Post("/api/v1/dags/"+dag.name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &startID}).
			ExpectStatus(http.StatusOK).Send(t)
		status = waitForEditRetryStoredStatus(t, server, dag.name, startID, ir.Succeeded)
		require.Equal(t, []string{"stamp=value-2"}, status.ParamsList)
		require.Equal(t, 2, dag.evals(t))
	})

	// The run gets the params as the request gave them: a value without a name
	// stays the value of its own param, and a JSON value keeps its type.
	t.Run("KeepsTheGivenParams", func(t *testing.T) {
		t.Parallel()
		for name, queue := range map[string]string{"intg_eval_given": "", "intg_eval_given_queue": "queue: q-${params.x}\n"} {
			file := filepath.Join(t.TempDir(), "params.json")
			spec := fmt.Sprintf(`name: %s
%sparams:
  - name: x
    eval: '$(echo computed)'
  - bee
  - name: count
    type: integer
    default: 1
steps:
  - run: printf '%%s' "$DAG_PARAMS_JSON" > "%s"
`, name, queue, file)
			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
				ExpectStatus(http.StatusCreated).Send(t)

			startID, enqueueID, params := "start", "enqueue", `{"count": 3}`
			server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &startID, Params: &params}).
				ExpectStatus(http.StatusOK).Send(t)
			status := waitForEditRetryStoredStatus(t, server, name, startID, ir.Succeeded)
			require.Equal(t, []string{"x=computed", "2=bee", "count=3"}, status.ParamsList)
			payload, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Contains(t, string(payload), `{"count": 3`)

			server.Client().Post("/api/v1/dags/"+name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: &enqueueID, Params: &params}).
				ExpectStatus(http.StatusOK).Send(t)
			status = waitForEditRetryStoredStatus(t, server, name, enqueueID, ir.Queued)
			if queue == "" {
				require.Equal(t, []string{"2=bee", "count=3"}, status.ParamsList)
			} else {
				require.Equal(t, []string{"x=computed", "2=bee", "count=3"}, status.ParamsList)
			}
		}
	})

	// The size limit holds for the params that the run gets, the computed ones
	// included.
	t.Run("LimitsTheParamsOfTheRun", func(t *testing.T) {
		t.Parallel()
		dag := createEvalDAG(t, server, "intg_eval_limit", "queue: q-${params.stamp}\n")
		params := `{"WEBHOOK_PAYLOAD":"`
		params += strings.Repeat("a", launcher.MaxParamsSize-len(params)-2) + `"}`
		for _, path := range []string{"/start", "/enqueue"} {
			resp := server.Client().Post("/api/v1/dags/"+dag.name+path, api.EnqueueDAGDAGRunJSONRequestBody{Params: &params}).
				ExpectStatus(http.StatusBadRequest).Send(t)
			require.Contains(t, resp.Body, "byte limit")
		}
	})

	t.Run("FailedEvalFailsTheRun", func(t *testing.T) {
		t.Parallel()
		dagName := "intg_eval_fails"
		spec := fmt.Sprintf("name: %s\nparams:\n  - name: stamp\n    eval: \"$(exit 3)\"\nsteps:\n  - run: echo unreachable\n", dagName)
		runID := "eval-fails"
		server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, DagRunId: &runID}).
			ExpectStatus(http.StatusOK).Send(t)

		status := waitForEditRetryStoredStatus(t, server, dagName, runID, ir.Failed)
		require.Contains(t, status.Error, `parameter "stamp" eval failed`)
		require.Len(t, status.Nodes, 1)
		require.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
	})
}

// evalDAG is a DAG whose param stamp evaluates to value-<n>, where n counts
// the evals so far.
type evalDAG struct {
	name, spec, file string
}

func newEvalDAG(t *testing.T, name, fields string) evalDAG {
	t.Helper()
	file := filepath.Join(t.TempDir(), "evals")
	spec := fmt.Sprintf(`name: %s
%sparams:
  - name: stamp
    eval: '$(echo eval >> "%s"; grep -c eval "%s" | sed "s/^/value-/")'
steps:
  - name: first
    run: echo first
  - name: second
    run: echo ${params.stamp}
`, name, fields, file, file)
	return evalDAG{name: name, spec: spec, file: file}
}

func createEvalDAG(t *testing.T, server test.Server, name, fields string) evalDAG {
	t.Helper()
	dag := newEvalDAG(t, name, fields)
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dag.name, Spec: &dag.spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	return dag
}

// evals returns how many times stamp was evaluated.
func (d evalDAG) evals(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(d.file)
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	return strings.Count(string(data), "eval")
}
