// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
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
		requireRefusalReason(t, server.Client().Post("/api/v1/dags/singleton_exec_dag/start", api.ExecuteDAGJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t), "singleton_running")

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
		requireRefusalReason(t, server.Client().Post("/api/v1/dags/singleton_enq_run_dag/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t), "singleton_running")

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
		requireRefusalReason(t, server.Client().Post("/api/v1/dags/singleton_enq_q_dag/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t), "singleton_queued")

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
		requireRefusalReason(t, server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
			Spec:      spec,
			Name:      &name,
			Singleton: &singleton,
		}).ExpectStatus(http.StatusConflict).Send(t), "singleton_queued")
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
			resp := server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
			requireRefusalReason(t, resp, "service_running")
		})
	}
}

// A start with a dagRunId that the DAG already has is refused as
// run_id_exists on every start path, also when singleton would refuse it,
// so a client that repeats its start can tell that the first one landed.
func TestStartRefusesExistingDAGRunID(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	spec := "name: dup_run_dag\nsteps:\n  - name: main\n    run: echo ok\n"
	dag := server.DAG(t, spec)
	const dagRunID = "dup-run"
	ref := seedLatestDAGRunStatus(t, server, dag.DAG, dagRunID, ir.Succeeded, seedDAGRunStatusOptions{})
	// A live process of the DAG makes singleton refuse a start too.
	holdProcRecord(t, server, test.ReadRunStatus(server.Context, t, server.DAGRunRepository, ref))

	runID, singleton := dagRunID, true
	path := "/api/v1/dags/" + dag.FileName()
	for _, tt := range []struct {
		name string
		path string
		body any
	}{
		{"Start", path + "/start", api.ExecuteDAGJSONRequestBody{DagRunId: &runID, Singleton: &singleton}},
		{"StartSync", path + "/start-sync", api.ExecuteDAGSyncJSONRequestBody{DagRunId: &runID, Singleton: &singleton, Timeout: 5}},
		{"Enqueue", path + "/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{DagRunId: &runID, Singleton: &singleton}},
		{"StartFromSpec", "/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec, DagRunId: &runID, Singleton: &singleton}},
		{"EnqueueFromSpec", "/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: spec, DagRunId: &runID, Singleton: &singleton}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
			requireRefusalReason(t, resp, "run_id_exists")
		})
	}
}

// requireRefusalReason checks that resp is an API error whose details carry
// reason, and returns the details.
func requireRefusalReason(t *testing.T, resp *test.Response, reason string) map[string]any {
	t.Helper()

	var apiErr api.Error
	resp.Unmarshal(t, &apiErr)
	require.NotNil(t, apiErr.Details, apiErr.Message)
	require.Equal(t, reason, (*apiErr.Details)["reason"], apiErr.Message)
	return *apiErr.Details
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
