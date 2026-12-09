// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"context"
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
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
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

	in.run(nil, "start", "--project", "weather", "caller").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@project-"+weatherID)
	in.run(nil, "status", "--project", "weather", "caller").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()

	// A top-level run of the project's DAG goes to the worker in the project
	// too, and its status is the project's.
	require.NoError(t, os.Remove(filepath.Join(markers, "weather")))
	in.run(nil, "start", "--project", "weather", "gpu").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@project-"+weatherID)
	in.run(nil, "status", "--project", "weather", "gpu").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()

	in.run(nil, "start", "--project", "weather", library).ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "library"), filepath.Join("@project-"+weatherID, "@library"))

	in.run(nil, "start", library).ExpectExitCode(0)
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

	in.serve(t, nil, func(base string) {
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

	in.serve(t, nil, func(base string) {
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

// startCluster starts a coordinator and a worker labeled gpu for in, and
// returns what stops them. The test's end stops them too.
func startCluster(t *testing.T, in *libraryInstall) func() {
	t.Helper()
	coordinator, port := startCoordinator(t, in)
	worker := startWorker(t, in, port)
	return func() {
		worker.Stop()
		coordinator.Stop()
	}
}

// startCoordinator starts a coordinator for in, which the test's end stops,
// and returns it and its port.
func startCoordinator(t *testing.T, in *libraryInstall) (*harness.Process, int) {
	t.Helper()
	port := harness.FreePort(t)
	coordinator := in.dagu.StartWithEnv(in.env,
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	t.Cleanup(coordinator.Stop)
	waitForPort(t, coordinator, fmt.Sprintf("127.0.0.1:%d", port))
	return coordinator, port
}

// startWorker starts a worker labeled gpu for in that polls the coordinator
// at port, which the test's end stops.
func startWorker(t *testing.T, in *libraryInstall, port int) *harness.Process {
	t.Helper()
	worker := in.dagu.StartWithEnv(in.env,
		"worker",
		"--worker.id=gpu-1",
		"--worker.health-port=0",
		"--worker.labels=gpu=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", port),
	)
	t.Cleanup(worker.Stop)
	return worker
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
	startCluster(t, in)
	scheduler := in.dagu.StartWithEnv(append(slices.Clone(in.env),
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		scheduler.Stop()
		if t.Failed() {
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	in.run(nil, "enqueue", "--project", "weather", "gpu").ExpectExitCode(0)
	// The step creates the marker before it writes the log path to it.
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(data)) != ""
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not run on the worker")
	ranOn(t, marker, "@project-"+weatherID)
	in.run(nil, "status", "--project", "weather", "gpu").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()
}

// TestOlderWorkerGetsDefaultTasks proves Spec 102 "Distributed Execution":
// the coordinator gives a worker of a Dagu version without projects, whose
// heartbeats and polls do not say it has them, no task of another project,
// which waits, and logs why, while it still gives the worker the
// default project's tasks.
func TestOlderWorkerGetsDefaultTasks(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	in.write(t, "dags/gpu.yaml", workerDAG(filepath.Join(markers, "default")))
	in.write(t, "projects/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	coordinator, port := startCoordinator(t, in)
	older := startOlderWorker(t, port)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Worker gets only tasks of the default project's own DAGs")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the coordinator did not log why")

	weather := in.dagu.StartWithEnv(in.env, "start", "--project", "weather", "gpu")
	t.Cleanup(weather.Stop)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Holding dispatched task until a matching worker registers")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the weather run does not wait")

	defaultRun := in.dagu.StartWithEnv(in.env, "start", "gpu")
	t.Cleanup(defaultRun.Stop)
	task := older.nextTask(t)
	require.Equal(t, "gpu", task.GetTarget())
	require.Empty(t, task.GetProject().GetProjectId(), "the older worker got a task of another project")
}

// TestWorkerRefusesOlderCoordinator proves Spec 102 "Distributed
// Execution": a worker takes no task from a coordinator of a Dagu version
// without projects, whose answers do not say it serves them, and logs why.
func TestWorkerRefusesOlderCoordinator(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	worker := startWorker(t, in, startOlderCoordinator(t))
	require.Eventually(t, func() bool {
		return strings.Contains(worker.Output(), "Taking no task from a coordinator that answers without projects")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the worker did not log why")
}

// olderLabels are the labels of the older worker.
var olderLabels = map[string]string{"gpu": "true"}

// olderWorker is a worker of a Dagu version without projects, labeled gpu,
// which no dagu command runs: its heartbeats and polls do not say it has
// projects.
type olderWorker struct {
	client coordinatorv1.CoordinatorServiceClient
}

// startOlderWorker starts the heartbeats of an older worker to the
// coordinator at port, which end with the test, and returns the worker.
func startOlderWorker(t *testing.T, port int) olderWorker {
	t.Helper()
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	worker := olderWorker{client: coordinatorv1.NewCoordinatorServiceClient(conn)}
	ctx := t.Context()
	go func() {
		for {
			_, _ = worker.client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "gpu-old", Labels: olderLabels})
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return worker
}

// nextTask polls until the coordinator offers the worker a task, and
// returns the task.
func (w olderWorker) nextTask(t *testing.T) *coordinatorv1.Task {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for poll := 0; time.Now().Before(deadline); poll++ {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		resp, err := w.client.Poll(ctx, &coordinatorv1.PollRequest{
			WorkerId: "gpu-old",
			PollerId: fmt.Sprintf("gpu-old-%d", poll),
			Labels:   olderLabels,
		})
		cancel()
		if err == nil && resp.GetTask() != nil {
			return resp.GetTask()
		}
	}
	t.Fatal("the coordinator offered the older worker no task")
	return nil
}

// olderCoordinator is a coordinator of a Dagu version without projects,
// which no dagu command runs: it is healthy and answers heartbeats and polls
// without saying it serves projects.
type olderCoordinator struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
}

func (olderCoordinator) Heartbeat(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	return &coordinatorv1.HeartbeatResponse{}, nil
}

func (olderCoordinator) Poll(context.Context, *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
	return &coordinatorv1.PollResponse{}, nil
}

// startOlderCoordinator serves an older coordinator on 127.0.0.1 until the
// test ends, and returns its port.
func startOlderCoordinator(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, olderCoordinator{})
	grpc_health_v1.RegisterHealthServer(server, health.NewServer())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().(*net.TCPAddr).Port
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
