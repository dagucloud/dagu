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

// A DAG disabled after a run gets no new run from any request. The run's own
// DAG is found by the file the run came from, which names it otherwise.
func TestDisabledDAGFollowsCurrentDefinition(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const file = "disabled_file"
	const name = "disabled_renamed"
	steps := "name: " + name + "\nsteps:\n  - name: main\n    run: echo ok\n"
	path := filepath.Join(server.Config.Paths.DAGsDir, file+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(steps), 0o600))

	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+file+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	ended := started.DagRunId
	waitForDAGRunStatus(t, server, name, ended, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	require.NoError(t, os.WriteFile(path, []byte("disabled: true\n"+steps), 0o600))
	for _, tt := range []struct {
		name string
		path string
		body any
	}{
		{"Start", "/api/v1/dags/" + file + "/start", api.ExecuteDAGJSONRequestBody{}},
		{"StartSync", "/api/v1/dags/" + file + "/start-sync", api.ExecuteDAGSyncJSONRequestBody{Timeout: 5}},
		{"Enqueue", "/api/v1/dags/" + file + "/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{}},
		{"Retry", "/api/v1/dag-runs/" + name + "/" + ended + "/retry", api.RetryDAGRunJSONRequestBody{DagRunId: ended}},
		{"Reschedule", "/api/v1/dag-runs/" + name + "/" + ended + "/reschedule", api.RescheduleDAGRunJSONRequestBody{}},
		{"EditRetry", "/api/v1/dag-runs/" + name + "/" + ended + "/edit-retry", api.EditRetryDAGRunJSONRequestBody{Spec: steps}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
		})
	}
}

// A definition in a request that sets disabled: true gets no run, though the
// DAG's file does not.
func TestDisabledDefinitionInRequest(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const name = "disabled_in_request"
	const steps = "steps:\n  - name: main\n    run: echo ok\n"
	spec := steps
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	ended := started.DagRunId
	waitForDAGRunStatus(t, server, name, ended, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	disabled := "disabled: true\n" + steps
	specName := name
	for _, tt := range []struct {
		name string
		path string
		body any
	}{
		{"EditRetry", "/api/v1/dag-runs/" + name + "/" + ended + "/edit-retry", api.EditRetryDAGRunJSONRequestBody{Spec: "name: " + name + "\n" + disabled}},
		{"StartFromSpec", "/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: disabled, Name: &specName}},
		{"EnqueueFromSpec", "/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: disabled, Name: &specName}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server.Client().Post(tt.path, tt.body).ExpectStatus(http.StatusConflict).Send(t)
		})
	}
}

// A queue that reads a param gives each device its own queue, and singleton
// checks the queue that the request's params resolve.
func TestDynamicQueue(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const queueSpec = "params:\n  - DEVICE_ID\nqueue: \"bench-${params.DEVICE_ID}\"\n"
	const quickSteps = "steps:\n  - run: \"true\"\n"
	singleton := true
	device := func(id string) *string {
		params := "DEVICE_ID=" + id
		return &params
	}
	createDAG := func(t *testing.T, name, spec string) {
		t.Helper()
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).
			ExpectStatus(http.StatusCreated).Send(t)
	}
	requireQueued := func(t *testing.T, queueName string) {
		t.Helper()
		items, err := server.QueueStore.List(server.Context, queueName)
		require.NoError(t, err)
		require.Len(t, items, 1, queueName)
	}

	t.Run("EnqueueSingletonPerQueue", func(t *testing.T) {
		t.Parallel()
		createDAG(t, "dyn_queue_enqueue", queueSpec+quickSteps)
		enqueue := func(id string, want int) {
			t.Helper()
			server.Client().Post("/api/v1/dags/dyn_queue_enqueue/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
				Params: device(id), Singleton: &singleton,
			}).ExpectStatus(want).Send(t)
		}

		enqueue("enq-1", http.StatusOK)
		enqueue("enq-1", http.StatusConflict)
		enqueue("enq-2", http.StatusOK)
		requireQueued(t, "bench-enq-1")
		requireQueued(t, "bench-enq-2")
	})

	t.Run("OverrideReplacesTemplate", func(t *testing.T) {
		t.Parallel()
		createDAG(t, "dyn_queue_override", queueSpec+quickSteps)
		enqueue := func(id, queueName string, want int) {
			t.Helper()
			server.Client().Post("/api/v1/dags/dyn_queue_override/enqueue", api.EnqueueDAGDAGRunJSONRequestBody{
				Params: device(id), Queue: &queueName,
			}).ExpectStatus(want).Send(t)
		}

		// The template would resolve to an invalid name; the override is used
		// instead.
		enqueue("a/b", "dyn-override", http.StatusOK)
		requireQueued(t, "dyn-override")
		enqueue("ovr-1", "../escape", http.StatusBadRequest)
	})

	t.Run("InlineSpecEnqueue", func(t *testing.T) {
		t.Parallel()
		name := "dyn_queue_inline"
		enqueue := func(want int) {
			t.Helper()
			server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
				Spec: queueSpec + quickSteps, Name: &name, Params: device("inline-1"), Singleton: &singleton,
			}).ExpectStatus(want).Send(t)
		}

		enqueue(http.StatusOK)
		enqueue(http.StatusConflict)
		requireQueued(t, "bench-inline-1")
	})

	// Rescheduling from the stored snapshot and from the current file both
	// resolve the queue from the params of the run they reschedule.
	t.Run("RescheduleResolvesQueue", func(t *testing.T) {
		t.Parallel()
		createDAG(t, "dyn_queue_reschedule", queueSpec+quickSteps)
		for _, useCurrentFile := range []bool{false, true} {
			id := fmt.Sprintf("resched-%t", useCurrentFile)
			resp := server.Client().Post("/api/v1/dags/dyn_queue_reschedule/start", api.ExecuteDAGJSONRequestBody{
				Params: device(id),
			}).ExpectStatus(http.StatusOK).Send(t)
			var started api.ExecuteDAG200JSONResponse
			resp.Unmarshal(t, &started)
			waitForDAGRunStatus(t, server, "dyn_queue_reschedule", started.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
				return status.Status == ir.Succeeded
			})

			server.Client().Post("/api/v1/dag-runs/dyn_queue_reschedule/"+started.DagRunId+"/reschedule",
				api.RescheduleDAGRunJSONRequestBody{UseCurrentDagFile: &useCurrentFile},
			).ExpectStatus(http.StatusOK).Send(t)
			requireQueued(t, "bench-"+id)
		}
	})

	t.Run("StartSingletonPerQueue", func(t *testing.T) {
		t.Parallel()
		release := newHoldFile(t)
		createDAG(t, "dyn_queue_start", queueSpec+fmt.Sprintf("steps:\n  - name: hold\n    run: |\n%s",
			indentCommandBlock(holdUntilFileExistsCommand(release), 6)))
		start := func(id string, want int) string {
			t.Helper()
			resp := server.Client().Post("/api/v1/dags/dyn_queue_start/start", api.ExecuteDAGJSONRequestBody{
				Params: device(id), Singleton: &singleton,
			}).ExpectStatus(want).Send(t)
			if want != http.StatusOK {
				return ""
			}
			var started api.ExecuteDAG200JSONResponse
			resp.Unmarshal(t, &started)
			return started.DagRunId
		}

		first := start("start-1", http.StatusOK)
		waitForDAGRunStatus(t, server, "dyn_queue_start", first, 5*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Running
		})
		start("start-1", http.StatusConflict)
		second := start("start-2", http.StatusOK)

		releaseHoldFile(t, release)
		for _, runID := range []string{first, second} {
			waitForDAGRunStatus(t, server, "dyn_queue_start", runID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
				return status.Status == ir.Succeeded
			})
		}
	})
}
