// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Whatever starts a run, the run is recorded in the queue that its DAG names,
// and its steps get the env entries and the dotenv file that read a param.
func TestEveryStartResolvesTheDAG(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	t.Parallel()
	server := test.SetupServer(t)
	dotenv := filepath.Join(t.TempDir(), "env.")
	require.NoError(t, os.WriteFile(dotenv+"east", []byte("FROM_FILE=file"), 0600))

	const given, computed = "default: east", "eval: '$(echo east)'"
	fields := []struct{ name, zone, queue, wantQueue string }{
		{name: "env", zone: computed},
		{name: "queue_const", zone: given, queue: "queue: q-${consts.site}\n", wantQueue: "q-main"},
		{name: "queue_param", zone: given, queue: "queue: q-${params.zone}\n", wantQueue: "q-east"},
		{name: "queue_eval_param", zone: computed, queue: "queue: q-${params.zone}\n", wantQueue: "q-east"},
		{name: "queue_beside_eval", zone: computed, queue: "queue: q-${params.site}\n", wantQueue: "q-param"},
	}
	for _, way := range startWays {
		for _, field := range fields {
			t.Run(way.name+"/"+field.name, func(t *testing.T) {
				t.Parallel()
				name := way.name + "_" + field.name
				run := startedRun{server: server, name: name, id: "run_" + name, spec: fmt.Sprintf(`name: %s
%sconsts:
  - site: main
params:
  - name: site
    default: param
  - name: zone
    %s
dotenv: %s${params.zone}
env:
  - ZONE: in-${params.zone}
steps:
  - name: first
    run: echo first
  - name: show
    run: echo "$ZONE $FROM_FILE"
    output: SHOWN
`, name, field.queue, field.zone, dotenv)}
				run.file = server.CreateDAGFile(t, server.Config.Paths.DAGsDir, name, []byte(run.spec))

				status := way.start(t, run)
				require.Equal(t, ir.Succeeded, status.Status, status.Error)
				assert.Equal(t, cmp.Or(field.wantQueue, name), status.ProcGroup)
				assert.Equal(t, []string{"site=param", "zone=east"}, status.ParamsList)
				assert.Equal(t, "in-east file", test.StatusOutputValue(t, status, "SHOWN"))
			})
		}
	}
}

// startedRun is a run of a DAG that is started in one of startWays.
type startedRun struct {
	server               test.Server
	name, spec, file, id string
}

var startWays = []struct {
	name  string
	start func(t *testing.T, run startedRun) *ir.DAGRunStatus
}{
	{name: "cli_start", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "start", "--run-id", run.id, run.file)
		return run.wait(t)
	}},
	{name: "cli_only", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "start", "--run-id", run.id, "--only", "show", run.file)
		return run.wait(t)
	}},
	{name: "cli_reuse_from", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "start", "--run-id", "source_"+run.id, run.file)
		run.cli(t, "start", "--run-id", run.id, "--reuse-from", "source_"+run.id, run.file)
		return run.wait(t)
	}},
	{name: "cli_enqueue", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "enqueue", "--run-id", run.id, run.file)
		return run.dequeue(t)
	}},
	{name: "cli_retry", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "start", "--run-id", run.id, run.file)
		run.cli(t, "retry", "--run-id", run.id, run.name)
		return run.wait(t)
	}},
	{name: "schedule", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		dag, err := spec.Load(run.server.Context, run.file, spec.OnlyMetadata(), spec.WithoutEval())
		require.NoError(t, err)
		require.NoError(t, run.scheduler().HandleJob(run.server.Context, scheduler.DAGEntry{DefinitionID: run.name, DAG: dag},
			dispatch.DispatchOperationStart, run.id, ir.TriggerTypeScheduler, time.Now(), ""))
		return run.wait(t)
	}},
	{name: "api_start", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dags/"+run.name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &run.id})
		return run.wait(t)
	}},
	{name: "api_only", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dags/"+run.name+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &run.id, Steps: &[]string{"show"}})
		return run.wait(t)
	}},
	{name: "api_enqueue", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dags/"+run.name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: &run.id})
		return run.dequeue(t)
	}},
	{name: "api_spec", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{DagRunId: &run.id, Spec: run.spec})
		return run.wait(t)
	}},
	{name: "api_spec_only", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{DagRunId: &run.id, Spec: run.spec, Steps: &[]string{"show"}})
		return run.wait(t)
	}},
	{name: "api_spec_enqueue", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.post(t, "/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{DagRunId: &run.id, Spec: run.spec})
		return run.dequeue(t)
	}},
	{name: "api_reschedule", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		run.cli(t, "start", "--run-id", "source_"+run.id, run.file)
		current := true
		run.post(t, "/dag-runs/"+run.name+"/source_"+run.id+"/reschedule", api.RescheduleDAGRunJSONRequestBody{DagRunId: &run.id, UseCurrentDagFile: &current})
		return run.dequeue(t)
	}},
	{name: "sub_dag", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		return run.child(t, "")
	}},
	{name: "local_sub_dag", start: func(t *testing.T, run startedRun) *ir.DAGRunStatus {
		return run.child(t, "---\n"+run.spec)
	}},
}

func (r startedRun) cli(t *testing.T, args ...string) {
	t.Helper()
	test.RunBuiltCLI(t, r.server.Helper, nil, args...)
}

func (r startedRun) post(t *testing.T, path string, body any) {
	t.Helper()
	r.server.Client().Post("/api/v1"+path, body).ExpectStatus(http.StatusOK).Send(t)
}

func (r startedRun) scheduler() *scheduler.DAGExecutor {
	return scheduler.NewDAGExecutor(nil, r.server.SubCmdBuilder, config.ExecutionModeLocal, r.server.Config.Paths.BaseConfig)
}

func (r startedRun) wait(t *testing.T) *ir.DAGRunStatus {
	t.Helper()
	return waitForEditRetryStoredStatus(t, r.server, r.name, r.id, ir.Succeeded)
}

// dequeue runs the queued run as the scheduler does.
func (r startedRun) dequeue(t *testing.T) *ir.DAGRunStatus {
	t.Helper()
	ctx := r.server.Context
	attempt, err := r.server.DAGRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(r.name, r.id))
	require.NoError(t, err)
	dag, err := attempt.ReadDAG(ctx)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, status.Status)
	require.NoError(t, r.scheduler().ExecuteDAG(ctx, dag, dispatch.DispatchOperationRetry, r.id, status, status.TriggerType, ""))
	return r.wait(t)
}

// child runs the DAG as the child of a new DAG, whose file ends with docs.
func (r startedRun) child(t *testing.T, docs string) *ir.DAGRunStatus {
	t.Helper()
	parent := r.name + "_up"
	file := r.server.CreateDAGFile(t, r.server.Config.Paths.DAGsDir, parent, fmt.Appendf(nil, `name: %s
steps:
  - name: call
    action: dag.run
    with:
      dag: %s
%s`, parent, r.name, docs))
	r.cli(t, "start", "--run-id", r.id, file)

	ctx, root := r.server.Context, ir.NewDAGRunRef(parent, r.id)
	attempt, err := r.server.DAGRunRepository.FindAttempt(ctx, root)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	attempt, err = r.server.DAGRunRepository.FindSubAttempt(ctx, root, status.Nodes[0].SubRuns[0].DAGRunID)
	require.NoError(t, err)
	status, err = attempt.ReadStatus(ctx)
	require.NoError(t, err)
	return status
}
