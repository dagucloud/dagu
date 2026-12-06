// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestSingleton(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	t.Run("ExecuteDAGConflict", func(t *testing.T) {
		t.Parallel()
		release := newHoldFile(t)
		spec := fmt.Sprintf(`
steps:
  - name: sleep
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))
		// Create a new DAG
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "singleton_exec_dag",
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Execute the DAG
		singleton := true
		resp := server.Client().Post("/api/v1/dags/singleton_exec_dag/start", api.ExecuteDAGJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)
		require.NotEmpty(t, execResp.DagRunId)

		// Wait for it to be running
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/singleton_exec_dag/dag-runs/%s", execResp.DagRunId)
			statusResp := server.Client().Get(url).ExpectStatus(http.StatusOK).Send(t)
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			statusResp.Unmarshal(t, &dagRunStatus)
			return dagRunStatus.DagRun.Status == api.Status(ir.Running)
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)

		// Try to execute it again with singleton: true - should conflict
		server.Client().Post("/api/v1/dags/singleton_exec_dag/start", api.ExecuteDAGJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t)

		releaseHoldFile(t, release)
		waitForDAGRunStatus(t, server, "singleton_exec_dag", execResp.DagRunId, 5*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded
		})

		// Clean up (deleting the DAG will eventually stop the run)
		_ = server.Client().Delete("/api/v1/dags/singleton_exec_dag").ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("EnqueueDAGConflict_Running", func(t *testing.T) {
		t.Parallel()
		release := newHoldFile(t)
		spec := fmt.Sprintf(`
steps:
  - name: sleep
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))
		// Create a new DAG
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "singleton_enq_run_dag",
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Execute the DAG
		resp := server.Client().Post("/api/v1/dags/singleton_enq_run_dag/start", api.ExecuteDAGJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)

		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)

		// Wait for it to be running
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/singleton_enq_run_dag/dag-runs/%s", execResp.DagRunId)
			statusResp := server.Client().Get(url).ExpectStatus(http.StatusOK).Send(t)
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			statusResp.Unmarshal(t, &dagRunStatus)
			return dagRunStatus.DagRun.Status == api.Status(ir.Running)
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)

		// Try to enqueue it with singleton: true - should conflict because it's running
		singleton := true
		server.Client().Post("/api/v1/dags/singleton_enq_run_dag/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t)

		releaseHoldFile(t, release)
		waitForDAGRunStatus(t, server, "singleton_enq_run_dag", execResp.DagRunId, 5*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded
		})

		// Clean up
		_ = server.Client().Delete("/api/v1/dags/singleton_enq_run_dag").ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("EnqueueDAGConflict_Queued", func(t *testing.T) {
		t.Parallel()
		spec := `
steps:
  - name: sleep
    run: sleep 10
`
		// Create a new DAG
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: "singleton_enq_q_dag",
			Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)

		// Enqueue the DAG
		resp := server.Client().Post("/api/v1/dags/singleton_enq_q_dag/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)

		var enqueueResp api.EnqueueDAGDAGRun200JSONResponse
		resp.Unmarshal(t, &enqueueResp)

		// Try to enqueue it again with singleton: true - should conflict because it's already queued
		singleton := true
		server.Client().Post("/api/v1/dags/singleton_enq_q_dag/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t)

		// Clean up
		_ = server.Client().Delete("/api/v1/dags/singleton_enq_q_dag").ExpectStatus(http.StatusNoContent).Send(t)
	})

	t.Run("EnqueueDAGRunFromSpecConflict", func(t *testing.T) {
		t.Parallel()
		spec := `
name: singleton_inline_enq_dag
steps:
  - name: sleep
    run: sleep 10
`
		name := "singleton_inline_enq_dag"
		resp := server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
			Spec: spec,
			Name: &name,
		}).ExpectStatus(http.StatusOK).Send(t)

		var enqueueResp api.EnqueueDAGRunFromSpec200JSONResponse
		resp.Unmarshal(t, &enqueueResp)
		require.NotEmpty(t, enqueueResp.DagRunId)

		singleton := true
		server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
			Spec:      spec,
			Name:      &name,
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t)
	})
}

// A DAG with a restart_policy has one run at a time: no request starts a run
// next to the active one. Once none is active, a manual start works again. The
// process of an ended run, which cleans up after the final status, changes
// neither.
func TestServiceDAGRunsOneAtATime(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const name = "service_dag"
	spec := fmt.Sprintf(`name: %s
restart_policy: always
restart_wait_sec: 1
steps:
  - name: main
    run: echo ok
`, name)
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)

	start := func() *ir.DAGRunStatus {
		var started api.ExecuteDAG200JSONResponse
		server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
		return waitForDAGRunStatus(t, server, name, started.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded
		})
	}
	holdProcRecord(t, server, start())
	last := start()
	holdProcRecord(t, server, last)
	ended := last.DAGRunID

	server.Client().Post("/api/v1/dags/"+name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	specName := name
	for _, tt := range []struct {
		name string
		path string
		body any
	}{
		{"Start", "/api/v1/dags/" + name + "/start", api.ExecuteDAGJSONRequestBody{}},
		{"StartSteps", "/api/v1/dags/" + name + "/start", api.ExecuteDAGJSONRequestBody{Steps: &[]string{"main"}}},
		{"StartSync", "/api/v1/dags/" + name + "/start-sync", api.ExecuteDAGSyncJSONRequestBody{Timeout: 5}},
		{"Enqueue", "/api/v1/dags/" + name + "/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}},
		{"StartFromSpec", "/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, Name: &specName}},
		{"EnqueueFromSpec", "/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: spec, Name: &specName}},
		{"Retry", "/api/v1/dag-runs/" + name + "/" + ended + "/retry", api.RetryDAGRunJSONRequestBody{DagRunId: ended}},
		{"Reschedule", "/api/v1/dag-runs/" + name + "/" + ended + "/reschedule", api.RescheduleDAGRunJSONRequestBody{}},
		{"EditRetry", "/api/v1/dag-runs/" + name + "/" + ended + "/edit-retry", api.EditRetryDAGRunJSONRequestBody{Spec: spec}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
		})
	}
}

// holdProcRecord keeps a live process record for an ended run until the test
// ends, as the run's process does while it cleans up.
func holdProcRecord(t *testing.T, server test.Server, status *ir.DAGRunStatus) {
	t.Helper()

	group := (&ir.DAG{Name: status.Name}).ProcGroup()
	// The record of the run's own process may share the file name of this one.
	require.Eventually(t, func() bool {
		alive, err := server.ProcRepository.IsRunAlive(server.Context, group, status.DAGRun())
		return err == nil && !alive
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)
	handle, err := server.ProcRepository.Acquire(server.Context, group, proc.ProcMeta{
		Name:         status.Name,
		DAGRunID:     status.DAGRunID,
		AttemptID:    status.AttemptID,
		RootName:     status.Name,
		RootDAGRunID: status.DAGRunID,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Stop(server.Context)) })
}

// The scheduler follows the current definition, so neither a run whose snapshot
// predates the restart_policy nor a spec in the request gets around it.
func TestServiceDAGFollowsCurrentDefinition(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const name = "service_dag_later"
	const steps = `steps:
  - name: main
    run: echo ok
`
	plain := steps
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &plain}).
		ExpectStatus(http.StatusCreated).Send(t)

	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	ended := started.DagRunId
	waitForDAGRunStatus(t, server, name, ended, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	server.Client().Put("/api/v1/dags/"+name+"/spec", api.UpdateDAGSpecJSONRequestBody{
		Spec: "restart_policy: always\nrestart_wait_sec: 1\n" + steps,
	}).ExpectStatus(http.StatusOK).Send(t)
	server.Client().Post("/api/v1/dags/"+name+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	specName := name
	for _, tt := range []struct {
		name string
		path string
		body any
	}{
		{"Retry", "/api/v1/dag-runs/" + name + "/" + ended + "/retry", api.RetryDAGRunJSONRequestBody{DagRunId: ended}},
		{"Reschedule", "/api/v1/dag-runs/" + name + "/" + ended + "/reschedule", api.RescheduleDAGRunJSONRequestBody{}},
		{"EditRetry", "/api/v1/dag-runs/" + name + "/" + ended + "/edit-retry", api.EditRetryDAGRunJSONRequestBody{Spec: "name: " + name + "\n" + steps}},
		{"StartFromSpec", "/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: steps, Name: &specName}},
		{"EnqueueFromSpec", "/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: steps, Name: &specName}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
		})
	}
}

func TestDynamicQueueEnqueueAndSingleton(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const dagName = "dyn_q_enq"
	specYAML := "params:\n  - DEVICE_ID\nqueue: \"bench-${params.DEVICE_ID}\"\nsteps:\n  - name: s1\n    run: echo ok\n"
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &specYAML}).
		ExpectStatus(http.StatusCreated).Send(t)

	singleton := true
	p1, p2 := "DEVICE_ID=unit-01", "DEVICE_ID=unit-02"
	ovr, badOvr := "custom-ovr", "../bad"

	// Dynamic queue resolves per params, singleton blocks same device and allows other device.
	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p1, Singleton: &singleton}).
		ExpectStatus(http.StatusOK).Send(t)
	items, err := server.QueueStore.List(t.Context(), "bench-unit-01")
	require.NoError(t, err)
	require.Len(t, items, 1)

	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p1, Singleton: &singleton}).
		ExpectStatus(http.StatusConflict).Send(t)
	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p2, Singleton: &singleton}).
		ExpectStatus(http.StatusOK).Send(t)

	// Explicit queue override survives ResolveRuntimeParams; unsafe overrides return 400.
	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p1, Queue: &ovr}).
		ExpectStatus(http.StatusOK).Send(t)
	pSlash := "DEVICE_ID=foo/bar"
	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &pSlash, Queue: &ovr}).
		ExpectStatus(http.StatusOK).Send(t)
	ovrItems, err := server.QueueStore.List(t.Context(), ovr)
	require.NoError(t, err)
	require.Len(t, ovrItems, 2)
	server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p1, Queue: &badOvr}).
		ExpectStatus(http.StatusBadRequest).Send(t)

	// Inline spec enqueue resolves dynamic queue after WithoutEval load and validates params/singleton.
	inlineName := "dyn_q_inline"
	server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: specYAML, Name: &inlineName, Params: &p1, Singleton: &singleton}).
		ExpectStatus(http.StatusOK).Send(t)
	server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: specYAML, Name: &inlineName, Params: &p1, Singleton: &singleton}).
		ExpectStatus(http.StatusConflict).Send(t)

	// Active distributed run lease enforces singleton; stale lease does not.
	now := time.Now().UTC()
	for _, tc := range []struct {
		id, q string
		ts    time.Time
		want  int
	}{
		{"fresh-run", "bench-dist-fresh", now, http.StatusConflict},
		{"stale-run", "bench-dist-stale", now.Add(-5 * time.Minute), http.StatusOK},
	} {
		ref := ir.NewDAGRunRef(dagName, tc.id)
		require.NoError(t, server.DAGRunLeaseStore.Upsert(server.Context, dispatch.DAGRunLease{
			AttemptKey:      ir.GenerateAttemptKey(dagName, tc.id, dagName, tc.id, "att-"+tc.id),
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "att-" + tc.id,
			QueueName:       tc.q,
			WorkerID:        "worker-1",
			ClaimedAt:       tc.ts.UnixMilli(),
			LastHeartbeatAt: tc.ts.UnixMilli(),
		}))
		p := "DEVICE_ID=" + tc.q[len("bench-"):]
		server.Client().Post("/api/v1/dags/"+dagName+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{Params: &p, Singleton: &singleton}).
			ExpectStatus(tc.want).Send(t)
	}

	// Start and inline-spec start resolve dynamic queue before singleton check.
	pFresh, pOther := "DEVICE_ID=dist-fresh", "DEVICE_ID=dist-other"
	server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{Params: &pFresh, Singleton: &singleton}).
		ExpectStatus(http.StatusConflict).Send(t)
	var startResp api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{Params: &pOther, Singleton: &singleton}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &startResp)
	waitForDAGRunStatus(t, server, dagName, startResp.DagRunId, 10*time.Second, func(s *ir.DAGRunStatus) bool {
		return s.Status == ir.Succeeded
	})

	inlineStart := "dyn_q_inline_start"
	inlineRef := ir.NewDAGRunRef(inlineStart, "inline-fresh")
	require.NoError(t, server.DAGRunLeaseStore.Upsert(server.Context, dispatch.DAGRunLease{
		AttemptKey:      ir.GenerateAttemptKey(inlineStart, inlineRef.ID, inlineStart, inlineRef.ID, "att-inline"),
		DAGRun:          inlineRef,
		Root:            inlineRef,
		AttemptID:       "att-inline",
		QueueName:       "bench-dist-fresh",
		WorkerID:        "worker-1",
		ClaimedAt:       now.UnixMilli(),
		LastHeartbeatAt: now.UnixMilli(),
	}))
	server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: specYAML, Name: &inlineStart, Params: &pFresh, Singleton: &singleton}).
		ExpectStatus(http.StatusConflict).Send(t)
	var inlineStartResp api.ExecuteDAGRunFromSpec200JSONResponse
	server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: specYAML, Name: &inlineStart, Params: &pOther, Singleton: &singleton}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &inlineStartResp)
	waitForDAGRunStatus(t, server, inlineStart, inlineStartResp.DagRunId, 10*time.Second, func(s *ir.DAGRunStatus) bool {
		return s.Status == ir.Succeeded
	})

	t.Run("EvaluatedQueueParamFrozenForSubprocess", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fixture uses a POSIX shell snippet")
		}
		countFile := filepath.Join(t.TempDir(), "eval-count")
		evalCmd := fmt.Sprintf("`sh -c 'f=%q; n=0; [ -f \"$f\" ] && n=$(cat \"$f\"); n=$((n+1)); printf %%s $n > \"$f\"; printf dev-%%s $n'`", countFile)
		evalSpec := fmt.Sprintf(`dates:
  target_day: -1d
queue: "bench-${params.ID}"
params:
  - name: ID
    eval: %q
  - name: DAY
    eval: "${dates.target_day}"
steps:
  - name: s1
    run: "true"
`, evalCmd)
		const evalDag = "dyn_q_eval_freeze"
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: evalDag, Spec: &evalSpec}).
			ExpectStatus(http.StatusCreated).Send(t)

		resp := server.Client().Post("/api/v1/dags/"+evalDag+"/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}).
			ExpectStatus(http.StatusOK).Send(t)
		var enqResp api.EnqueueDAGDAGRun200JSONResponse
		resp.Unmarshal(t, &enqResp)

		countBytes, err := os.ReadFile(countFile)
		require.NoError(t, err)
		require.Equal(t, "1", string(countBytes))

		snapshot := snapshotDAGOf(t, server, evalDag, enqResp.DagRunId)
		require.Equal(t, "bench-dev-1", snapshot.Queue)
		require.Contains(t, snapshot.DeferredParams, "DAY")

		status := waitForDAGRunStatus(t, server, evalDag, enqResp.DagRunId, 5*time.Second, func(s *ir.DAGRunStatus) bool {
			return s.Status == ir.Queued
		})
		require.Contains(t, status.ParamsList, "ID=dev-1")
	})

	t.Run("EvaluatedQueueParamFrozenForStart", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fixture uses a POSIX shell snippet")
		}
		countFile := filepath.Join(t.TempDir(), "eval-count")
		evalCmd := fmt.Sprintf("`sh -c 'f=%q; n=0; [ -f \"$f\" ] && n=$(cat \"$f\"); n=$((n+1)); printf %%s $n > \"$f\"; printf dev-%%s $n'`", countFile)
		evalSpec := fmt.Sprintf(`dates:
  target_day: -1d
queue: "bench-${params.ID}"
params:
  - name: ID
    eval: %q
  - name: DAY
    eval: "${dates.target_day}"
steps:
  - name: s1
    run: "true"
`, evalCmd)
		const evalStartDag = "dyn_q_eval_start_freeze"
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: evalStartDag, Spec: &evalSpec}).
			ExpectStatus(http.StatusCreated).Send(t)

		startSingleton := true
		resp := server.Client().Post("/api/v1/dags/"+evalStartDag+"/start", api.ExecuteDAGJSONRequestBody{
			Singleton: &startSingleton,
		}).ExpectStatus(http.StatusOK).Send(t)
		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)

		status := waitForDAGRunStatus(t, server, evalStartDag, execResp.DagRunId, 10*time.Second, func(s *ir.DAGRunStatus) bool {
			return s.Status == ir.Succeeded
		})
		countBytes, err := os.ReadFile(countFile)
		require.NoError(t, err)
		require.Equal(t, "1", string(countBytes))
		require.Contains(t, status.ParamsList, "ID=dev-1")
	})

	t.Run("EvaluatedJSONParamsPreserveTypes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fixture uses a POSIX shell snippet")
		}
		tmpDir := t.TempDir()
		countFile := filepath.Join(tmpDir, "eval-count")
		outFile := filepath.Join(tmpDir, "params.json")
		evalCmd := fmt.Sprintf("`sh -c 'f=%q; n=0; [ -f \"$f\" ] && n=$(cat \"$f\"); n=$((n+1)); printf %%s $n > \"$f\"; printf dev-%%s $n'`", countFile)
		evalSpec := fmt.Sprintf(`queue: "bench-${params.region}"
params:
  - name: region
    eval: %q
  - name: count
    type: integer
  - name: debug
    type: boolean
steps:
  - name: dump
    run: printf '%%s' "$DAG_PARAMS_JSON" > %q
`, evalCmd, outFile)
		const jsonDag = "dyn_q_json_types"
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: jsonDag, Spec: &evalSpec}).
			ExpectStatus(http.StatusCreated).Send(t)

		jsonParams := `{"count":3,"debug":true}`
		startSingleton := true
		resp := server.Client().Post("/api/v1/dags/"+jsonDag+"/start", api.ExecuteDAGJSONRequestBody{
			Params:    &jsonParams,
			Singleton: &startSingleton,
		}).ExpectStatus(http.StatusOK).Send(t)
		var execResp api.ExecuteDAG200JSONResponse
		resp.Unmarshal(t, &execResp)

		waitForDAGRunStatus(t, server, jsonDag, execResp.DagRunId, 10*time.Second, func(s *ir.DAGRunStatus) bool {
			return s.Status == ir.Succeeded
		})

		countBytes, err := os.ReadFile(countFile)
		require.NoError(t, err)
		require.Equal(t, "1", string(countBytes))

		rawCaptured, err := os.ReadFile(outFile)
		require.NoError(t, err)
		var captured map[string]any
		require.NoError(t, json.Unmarshal(rawCaptured, &captured))
		require.Equal(t, "dev-1", captured["region"])
		require.Equal(t, float64(3), captured["count"])
		require.Equal(t, true, captured["debug"])
	})
}
