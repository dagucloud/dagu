// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// weatherID is the ID newLibraryInstall registers namespace weather under.
const weatherID = "5b0c43a2-5f0e-4f55-9d0a-4a8f3c1c2e11"

// workerDAG returns a DAG whose one step runs on a worker labeled gpu and
// writes the path of its run's log to marker, which shows where it ran.
func workerDAG(marker string) string {
	return fmt.Sprintf("worker_selector:\n  gpu: \"true\"\nsteps:\n  - id: mark\n    run: echo \"$DAG_RUN_LOG_FILE\" > %q\n", marker)
}

// TestDistributedNamespaceRuns proves Spec 102 "Distributed Execution": a
// child of a run of a namespace other than the default one, and a child of a
// library DAG's run in either namespace, go to a worker, and the coordinator
// records each among the runs of the parent's namespace, where the parent
// finds its status. The worker keeps each namespace's runs apart.
func TestDistributedNamespaceRuns(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	// The default namespace has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	in.write(t, "namespaces/weather/caller.yaml", callerOf("gpu"))
	in.write(t, "library/remote.yaml", workerDAG(filepath.Join(markers, "library")))
	library := in.write(t, "library/etl.yaml", callerOf("remote"))
	stop := startCluster(t, in)
	defer stop()

	in.run(true, nil, "start", "--namespace", "weather", "caller").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@namespace-"+weatherID)
	in.run(true, nil, "status", "--namespace", "weather", "caller").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()

	// A top-level run of the namespace's DAG goes to the worker in the namespace
	// too, and its status is the namespace's.
	require.NoError(t, os.Remove(filepath.Join(markers, "weather")))
	in.run(true, nil, "start", "--namespace", "weather", "gpu").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@namespace-"+weatherID)
	in.run(true, nil, "status", "--namespace", "weather", "gpu").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()

	in.run(true, nil, "start", "--namespace", "weather", library).ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "library"), filepath.Join("@namespace-"+weatherID, "@library"))

	in.run(true, nil, "start", library).ExpectExitCode(0)
	got := ranOn(t, filepath.Join(markers, "library"), "@library")
	require.NotContains(t, got, "@namespace-")
}

// TestAPINamespaceRunOnWorker proves Spec 102 "Distributed Execution" for a
// run the API starts: a namespace's DAG started through the API, with the
// namespace named, goes to a worker, and the coordinator records the run
// among the namespace's runs, which the API reads only through the namespace.
func TestAPINamespaceRunOnWorker(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	// The default namespace has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(marker))
	stop := startCluster(t, in)
	defer stop()

	in.serve(t, true, nil, func(base string) {
		// The server opens the namespace's stores once it has read the registry.
		require.Eventually(t, func() bool {
			code, _ := get(t, base+"/dags?namespace=weather")
			return code == http.StatusOK
		}, harness.WaitTimeout(t), 50*time.Millisecond)

		code, body := post(t, base+"/dags/gpu/start?namespace=weather", "", "{}")
		require.Equal(t, http.StatusOK, code, body)
		var started struct {
			DagRunID string `json:"dagRunId"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		run := base + "/dag-runs/gpu/" + started.DagRunID
		require.Eventually(t, func() bool {
			code, body := get(t, run+"?namespace=weather")
			return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		ranOn(t, marker, "@namespace-"+weatherID)
		code, body = get(t, run)
		require.Equal(t, http.StatusNotFound, code, body)
	})
}

// TestNamespaceStepOnWorkerNode proves Spec 089 "Running a step on its
// nodes" in a namespace other than the default one: the API lists the worker
// node among the namespace's nodes, and a step of the namespace's DAG whose
// selector matches it runs on that worker.
func TestNamespaceStepOnWorkerNode(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	in.write(t, "namespaces/weather/fanout.yaml", fmt.Sprintf(
		"steps:\n  - id: mark\n    nodes: gpu=true\n    run: echo \"$DAG_RUN_LOG_FILE\" > %q\n", marker))
	stop := startCluster(t, in)
	defer stop()

	in.serve(t, true, nil, func(base string) {
		require.Eventually(t, func() bool {
			code, body := get(t, base+"/nodes?namespace=weather")
			return code == http.StatusOK && strings.Contains(body, `"name":"gpu-1"`) && strings.Contains(body, `"online":true`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)

		code, body := post(t, base+"/dags/fanout/start?namespace=weather", "", "{}")
		require.Equal(t, http.StatusOK, code, body)
		var started struct {
			DagRunID string `json:"dagRunId"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		require.Eventually(t, func() bool {
			code, body := get(t, base+"/dag-runs/fanout/"+started.DagRunID+"?namespace=weather")
			return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		ranOn(t, marker, "@namespace-"+weatherID)
	})
}

// TestNamespaceSkillOnWorker proves Spec 091 "The contract" in a namespace other
// than the default one: a step on a worker gets the skill that it names from
// the skills directory of the run's namespace. The default namespace has no
// skill of that name.
func TestNamespaceSkillOnWorker(t *testing.T) {
	t.Parallel()

	const body = "Report the rain in millimetres."
	var mu sync.Mutex
	var toolResult string
	calls := 0
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls++
		first := calls == 1
		if last := req.Messages[len(req.Messages)-1]; last.Role == "tool" {
			toolResult = last.Content
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[` +
				`{"id":"call_1","type":"function","function":{"name":"load_skill","arguments":"{\"name\":\"rain\"}"}}` +
				`]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`))
	}))
	defer llm.Close()

	in := newLibraryInstall(t)
	in.write(t, "namespaces/weather/skills/rain/SKILL.md", "---\nname: rain\ndescription: How to report rain\n---\n"+body+"\n")
	in.write(t, "namespaces/weather/ask.yaml", fmt.Sprintf(`worker_selector:
  gpu: "true"
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: How much rain fell?
      provider: local
      model: test-model
      base_url: %s
      skills: [rain]
`, llm.URL))
	stop := startCluster(t, in)
	defer stop()

	in.run(true, []string{"DAGU_CHECK_UPDATES=false"}, "start", "--namespace", "weather", "ask").ExpectExitCode(0)
	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, toolResult, body)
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
// namespaces on, and returns what stops them.
func startCluster(t *testing.T, in *libraryInstall) func() {
	t.Helper()
	coordinator, worker := startClusterWith(t, in, true, true)
	return func() {
		worker.Stop()
		coordinator.Stop()
	}
}

// startClusterWith starts a coordinator and a worker labeled gpu for in,
// each with namespaces on or off, and stops them when the test ends.
func startClusterWith(t *testing.T, in *libraryInstall, coordinatorNamespaces, workerNamespaces bool) (*harness.Process, *harness.Process) {
	t.Helper()
	envOf := func(namespaces bool) []string {
		if namespaces {
			return append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_NAMESPACES=true")
		}
		return in.env
	}
	port := harness.FreePort(t)
	coordinator := in.dagu.StartWithEnv(envOf(coordinatorNamespaces),
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	waitForPort(t, coordinator, fmt.Sprintf("127.0.0.1:%d", port))
	worker := in.dagu.StartWithEnv(envOf(workerNamespaces),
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

// TestQueuedNamespaceRunOnWorker proves Spec 102 "Distributed Execution" for
// the scheduler: a queued run of a namespace other than the default one goes
// from the namespace's queue to a worker, and is recorded in the namespace.
func TestQueuedNamespaceRunOnWorker(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	marker := filepath.Join(t.TempDir(), "weather")
	// The default namespace has a DAG of the same name, which never runs.
	in.write(t, "dags/gpu.yaml", "steps:\n  - id: noop\n    run: \"true\"\n")
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(marker))
	startClusterWith(t, in, true, true)
	scheduler := in.dagu.StartWithEnv(append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_NAMESPACES=true",
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		scheduler.Stop()
		if t.Failed() {
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	in.run(true, nil, "enqueue", "--namespace", "weather", "gpu").ExpectExitCode(0)
	// The step creates the marker before it writes the log path to it.
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(data)) != ""
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not run on the worker")
	ranOn(t, marker, "@namespace-"+weatherID)
	in.run(true, nil, "status", "--namespace", "weather", "gpu").ExpectExitCode(0)
	in.run(true, nil, "status", "gpu").ExpectNonZeroExitCode()
}

// TestOlderWorkerGetsDefaultTasks proves Spec 102 "Distributed Execution":
// a coordinator with namespaces on gives a worker without them no task of
// another namespace, which waits, and logs why, while the worker keeps
// running default-namespace runs.
func TestOlderWorkerGetsDefaultTasks(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	in.write(t, "dags/gpu.yaml", workerDAG(filepath.Join(markers, "default")))
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	coordinator, _ := startClusterWith(t, in, true, false)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Worker gets only tasks of the default namespace's own DAGs")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the coordinator did not log why")

	weather := in.dagu.StartWithEnv(append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_NAMESPACES=true"),
		"start", "--namespace", "weather", "gpu")
	t.Cleanup(weather.Stop)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Holding dispatched task until a matching worker registers")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the weather run does not wait")
	in.run(true, nil, "start", "gpu").ExpectExitCode(0)
	require.FileExists(t, filepath.Join(markers, "default"))
	require.NoFileExists(t, filepath.Join(markers, "weather"))
}

// TestWorkerRefusesOlderCoordinator proves Spec 102 "Distributed
// Execution": a worker with namespaces on takes no task from a coordinator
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
		return strings.Contains(worker.Output(), "Taking no task from a coordinator that answers without namespaces")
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
