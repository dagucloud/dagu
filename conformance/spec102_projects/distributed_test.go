// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// weatherID is the ID newLibraryInstall registers project weather under.
const weatherID = "5b0c43a2-5f0e-4f55-9d0a-4a8f3c1c2e11"

// workerDAG returns a DAG whose one step runs on a worker labeled gpu and
// writes the path of its run's log to marker, which shows where it ran.
func workerDAG(marker string) string {
	return fmt.Sprintf("worker_selector:\n  gpu: \"true\"\nsteps:\n  - id: mark\n    run: echo \"$DAG_RUN_LOG_FILE\" > %q\n", marker)
}

// TestDistributedProjectRuns proves Spec 102 "Distributed Execution": a
// child of a run of a project other than the default one, and a child of a
// library DAG's run in either project, go to a worker, and the coordinator
// records each among the runs of the parent's project, where the parent
// finds its status. The worker keeps each project's runs apart.
func TestDistributedProjectRuns(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	// The default project has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "projects/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	in.write(t, "projects/weather/caller.yaml", callerOf("gpu"))
	in.write(t, "library/remote.yaml", workerDAG(filepath.Join(markers, "library")))
	library := in.write(t, "library/etl.yaml", callerOf("remote"))
	stop := startCluster(t, in)
	defer stop()

	in.run(true, nil, "start", "--project", "weather", "caller").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@project-"+weatherID)
	in.run(true, nil, "status", "--project", "weather", "caller").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()

	// A top-level run of the project's DAG goes to the worker in the project
	// too, and its status is the project's.
	require.NoError(t, os.Remove(filepath.Join(markers, "weather")))
	in.run(true, nil, "start", "--project", "weather", "gpu").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@project-"+weatherID)
	in.run(true, nil, "status", "--project", "weather", "gpu").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()

	in.run(true, nil, "start", "--project", "weather", library).ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "library"), filepath.Join("@project-"+weatherID, "@library"))

	in.run(true, nil, "start", library).ExpectExitCode(0)
	got := ranOn(t, filepath.Join(markers, "library"), "@library")
	require.NotContains(t, got, "@project-")
}

// TestAPIProjectRunOnWorker proves Spec 102 "Distributed Execution" for a
// run the API starts: a project's DAG started through the API, with the
// project named, goes to a worker, and the coordinator records the run
// among the project's runs, which the API reads only through the project.
func TestAPIProjectRunOnWorker(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	// The default project has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "projects/weather/gpu.yaml", workerDAG(marker))
	stop := startCluster(t, in)
	defer stop()

	in.serve(t, true, nil, func(base string) {
		// The server opens the project's stores once it has read the registry.
		require.Eventually(t, func() bool {
			code, _ := get(t, base+"/dags?project=weather")
			return code == http.StatusOK
		}, harness.WaitTimeout(t), 50*time.Millisecond)

		code, body := post(t, base+"/dags/gpu/start?project=weather", "", "{}")
		require.Equal(t, http.StatusOK, code, body)
		var started struct {
			DagRunID string `json:"dagRunId"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		run := base + "/dag-runs/gpu/" + started.DagRunID
		require.Eventually(t, func() bool {
			code, body := get(t, run+"?project=weather")
			return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		ranOn(t, marker, "@project-"+weatherID)
		code, body = get(t, run)
		require.Equal(t, http.StatusNotFound, code, body)
	})
}

// TestProjectStepOnWorkerNode proves Spec 089 "Running a step on its
// nodes" in a project other than the default one: the API lists the worker
// node among the project's nodes, and a step of the project's DAG whose
// selector matches it runs on that worker.
func TestProjectStepOnWorkerNode(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	in.write(t, "projects/weather/fanout.yaml", fmt.Sprintf(
		"steps:\n  - id: mark\n    nodes: gpu=true\n    run: echo \"$DAG_RUN_LOG_FILE\" > %q\n", marker))
	stop := startCluster(t, in)
	defer stop()

	in.serve(t, true, nil, func(base string) {
		require.Eventually(t, func() bool {
			code, body := get(t, base+"/nodes?project=weather")
			return code == http.StatusOK && strings.Contains(body, `"name":"gpu-1"`) && strings.Contains(body, `"online":true`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)

		code, body := post(t, base+"/dags/fanout/start?project=weather", "", "{}")
		require.Equal(t, http.StatusOK, code, body)
		var started struct {
			DagRunID string `json:"dagRunId"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		require.Eventually(t, func() bool {
			code, body := get(t, base+"/dag-runs/fanout/"+started.DagRunID+"?project=weather")
			return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		ranOn(t, marker, "@project-"+weatherID)
	})
}

// ranOn reads the log path a step wrote to marker, requires that the step
// ran on worker gpu-1 in the directory named dir, and returns the path.
func ranOn(t *testing.T, marker, dir string) string {
	t.Helper()
	data, err := os.ReadFile(marker)
	require.NoError(t, err)
	got := filepath.Clean(strings.TrimSpace(string(data)))
	require.Contains(t, got, filepath.Join("worker-logs", "gpu-1", dir)+string(filepath.Separator))
	return got
}

// startCluster starts a coordinator and a worker labeled gpu for in, with
// projects on, and returns what stops them.
func startCluster(t *testing.T, in *libraryInstall) func() {
	t.Helper()
	coordinator, worker := startClusterWith(t, in, true, true)
	return func() {
		worker.Stop()
		coordinator.Stop()
	}
}

// startClusterWith starts a coordinator and a worker labeled gpu for in,
// each with projects on or off, and stops them when the test ends.
func startClusterWith(t *testing.T, in *libraryInstall, coordinatorProjects, workerProjects bool) (*harness.Process, *harness.Process) {
	t.Helper()
	envOf := func(projects bool) []string {
		if projects {
			return append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_PROJECTS=true")
		}
		return in.env
	}
	port := harness.FreePort(t)
	coordinator := in.dagu.StartWithEnv(envOf(coordinatorProjects),
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	waitForPort(t, coordinator, fmt.Sprintf("127.0.0.1:%d", port))
	worker := in.dagu.StartWithEnv(envOf(workerProjects),
		"worker",
		"--worker.id=gpu-1",
		"--worker.health-port=0",
		"--worker.labels=gpu=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", port),
	)
	t.Cleanup(func() {
		worker.Stop()
		coordinator.Stop()
	})
	return coordinator, worker
}

// TestQueuedProjectRunOnWorker proves Spec 102 "Distributed Execution" for
// the scheduler: a queued run of a project other than the default one goes
// from the project's queue to a worker, and is recorded in the project.
func TestQueuedProjectRunOnWorker(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	// The default project has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "projects/weather/gpu.yaml", workerDAG(marker))
	startClusterWith(t, in, true, true)
	scheduler := in.dagu.StartWithEnv(append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_PROJECTS=true",
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		scheduler.Stop()
		if t.Failed() {
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	in.run(true, nil, "enqueue", "--project", "weather", "gpu").ExpectExitCode(0)
	// The step creates the marker before it writes the log path to it.
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(data)) != ""
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not run on the worker")
	ranOn(t, marker, "@project-"+weatherID)
	in.run(true, nil, "status", "--project", "weather", "gpu").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()
}

// TestOlderWorkerGetsDefaultTasks proves Spec 102 "Distributed Execution":
// a coordinator with projects on gives a worker without them no task of
// another project, which waits, and logs why, while the worker keeps
// running default-project runs.
func TestOlderWorkerGetsDefaultTasks(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	in.write(t, "dags/gpu.yaml", workerDAG(filepath.Join(markers, "default")))
	in.write(t, "projects/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	coordinator, _ := startClusterWith(t, in, true, false)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Worker gets only tasks of the default project's own DAGs")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the coordinator did not log why")

	weather := in.dagu.StartWithEnv(append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_PROJECTS=true"),
		"start", "--project", "weather", "gpu")
	t.Cleanup(weather.Stop)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Holding dispatched task until a matching worker registers")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the weather run does not wait")
	in.run(true, nil, "start", "gpu").ExpectExitCode(0)
	require.FileExists(t, filepath.Join(markers, "default"))
	require.NoFileExists(t, filepath.Join(markers, "weather"))
}

// TestWorkerRefusesOlderCoordinator proves Spec 102 "Distributed
// Execution": a worker with projects on takes no task from a coordinator
// without them, and logs why.
func TestWorkerRefusesOlderCoordinator(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "default")
	in.write(t, "dags/gpu.yaml", workerDAG(marker))
	_, worker := startClusterWith(t, in, false, true)
	start := in.dagu.StartWithEnv(in.env, "start", "gpu")
	t.Cleanup(start.Stop)

	require.Eventually(t, func() bool {
		return strings.Contains(worker.Output(), "Taking no task from a coordinator that runs a Dagu version without projects")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the worker did not log why")
	require.NoFileExists(t, marker)
}

func waitForPort(t *testing.T, process *harness.Process, address string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		select {
		case <-process.Done():
			t.Fatalf("service exited during startup: %s", process.FailureOutput())
		default:
		}
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("service did not listen on %s", address)
}
