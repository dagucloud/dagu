// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// weatherID is the ID newLibraryInstall registers namespace weather under.
const weatherID = "5b0c43a2-5f0e-4f55-9d0a-4a8f3c1c2e11"

// onWorker makes a DAG's steps run on a worker labeled gpu.
const onWorker = "worker_selector:\n  gpu: \"true\"\n"

// workerDAG returns a DAG whose one step runs on a worker labeled gpu and
// writes the path of its run's log to marker, which shows where it ran.
func workerDAG(marker string) string {
	return onWorker + fmt.Sprintf("steps:\n  - id: mark\n    run: echo \"$DAG_RUN_LOG_FILE\" > %q\n", marker)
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

	in.run(nil, "start", "--namespace", "weather", "caller").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@namespace-"+weatherID)
	in.run(nil, "status", "--namespace", "weather", "caller").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()

	// A top-level run of the namespace's DAG goes to the worker in the namespace
	// too, and its status is the namespace's.
	require.NoError(t, os.Remove(filepath.Join(markers, "weather")))
	in.run(nil, "start", "--namespace", "weather", "gpu").ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "weather"), "@namespace-"+weatherID)
	in.run(nil, "status", "--namespace", "weather", "gpu").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()

	in.run(nil, "start", "--namespace", "weather", library).ExpectExitCode(0)
	ranOn(t, filepath.Join(markers, "library"), filepath.Join("@namespace-"+weatherID, "@library"))

	in.run(nil, "start", library).ExpectExitCode(0)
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

	in.serve(t, nil, func(base string) {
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

	in.serve(t, nil, func(base string) {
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

	in.run([]string{"DAGU_CHECK_UPDATES=false"}, "start", "--namespace", "weather", "ask").ExpectExitCode(0)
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
	startCluster(t, in)
	scheduler := in.dagu.StartWithEnv(append(slices.Clone(in.env),
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		scheduler.Stop()
		if t.Failed() {
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	in.run(nil, "enqueue", "--namespace", "weather", "gpu").ExpectExitCode(0)
	// The step creates the marker before it writes the log path to it.
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(data)) != ""
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not run on the worker")
	ranOn(t, marker, "@namespace-"+weatherID)
	in.run(nil, "status", "--namespace", "weather", "gpu").ExpectExitCode(0)
	in.run(nil, "status", "gpu").ExpectNonZeroExitCode()
}

// TestWorkerDAGRunResolvesInNamespace proves RFC 003 criterion 12 and Spec
// 102 "Distributed Execution": a dag.run inside a run of weather on a
// worker resolves in weather, then the library. The caller's child is
// weather's, not the default namespace's DAG of that name in the worker's own
// dags_dir; its shared is the library's; and its call of cleanup, which
// only the default namespace has, fails.
func TestWorkerDAGRunResolvesInNamespace(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := t.TempDir()
	// Each DAG writes the value that tells where it was found to the file
	// named after it.
	mark := func(name, value string) string {
		return fmt.Sprintf("steps:\n  - id: mark\n    run: printf %s > '%s'\n", value, filepath.ToSlash(filepath.Join(out, name)))
	}
	marked := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		return string(data)
	}
	in.write(t, "dags/child.yaml", mark("child", "default"))
	in.write(t, "dags/cleanup.yaml", mark("cleanup", "default"))
	in.write(t, "namespaces/weather/child.yaml", mark("child", "weather"))
	in.write(t, "library/shared.yaml", mark("shared", "library"))
	call := func(target string) string {
		return fmt.Sprintf("  - id: %[1]s\n    action: dag.run\n    with:\n      dag: %[1]s\n", target)
	}
	in.write(t, "namespaces/weather/caller.yaml", workerDAG(filepath.Join(out, "caller"))+call("child")+call("shared"))
	in.write(t, "namespaces/weather/stray.yaml", onWorker+callerOf("cleanup"))
	stop := startCluster(t, in)
	defer stop()

	in.run(nil, "start", "--namespace", "weather", "caller").ExpectExitCode(0)
	ranOn(t, filepath.Join(out, "caller"), "@namespace-"+weatherID)
	require.Equal(t, "weather", marked("child"))
	require.Equal(t, "library", marked("shared"))

	stray := in.run(nil, "start", "--namespace", "weather", "stray")
	stray.ExpectNonZeroExitCode()
	requireOutput(t, stray, `DAG cleanup is in neither namespace "weather" nor the library`)
	require.NoFileExists(t, filepath.Join(out, "cleanup"))
}

// TestWorkerReadsTaskNamespace proves RFC 003 criterion 37 and Spec 102
// "Distributed Execution": a step of weather's run on a worker reads
// weather's secret, profile default, and DAG state through the
// coordinator, where the default namespace holds other values of the same
// names.
func TestWorkerReadsTaskNamespace(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := t.TempDir()
	in.write(t, "dags/setter.yaml", setStateDAG("owner", "default", "global"))
	in.write(t, "namespaces/weather/setter.yaml", setStateDAG("owner", "weather", "global"))
	in.write(t, "namespaces/weather/reader.yaml", onWorker+"secrets:\n  - name: TOKEN\n    ref: api/token\n"+
		stateDAG(filepath.Join(out, "state.json"), "owner", "global")+fmt.Sprintf(
		"  - id: settings\n    run: printf '%%s|%%s' \"$TOKEN\" \"$TIER\" > '%s'; echo \"$DAG_RUN_LOG_FILE\" > '%s'\n",
		filepath.ToSlash(filepath.Join(out, "settings")), filepath.ToSlash(filepath.Join(out, "ran"))))

	in.serve(t, nil, func(base string) {
		for _, namespace := range []string{"default", "weather"} {
			query := "?namespace=" + namespace
			// The server opens weather's stores after it reports healthy.
			var code int
			var body string
			require.Eventually(t, func() bool {
				code, body = post(t, base+"/secrets"+query, "", fmt.Sprintf(
					`{"ref":"api/token","providerType":"dagu-managed","value":"%s-token"}`, namespace))
				return code != http.StatusServiceUnavailable
			}, harness.WaitTimeout(t), 100*time.Millisecond)
			require.Equal(t, http.StatusCreated, code, body)
			code, body = authorized(t, http.MethodPut, base+"/profiles/_defaults/variables/TIER"+query, "",
				fmt.Sprintf(`{"value":%q}`, namespace))
			require.Equal(t, http.StatusOK, code, body)
		}
	})
	in.run(nil, "start", "setter").ExpectExitCode(0)
	in.run(nil, "start", "--namespace", "weather", "setter").ExpectExitCode(0)
	stop := startCluster(t, in)
	defer stop()

	in.run(nil, "start", "--namespace", "weather", "reader").ExpectExitCode(0)
	ranOn(t, filepath.Join(out, "ran"), "@namespace-"+weatherID)
	settings, err := os.ReadFile(filepath.Join(out, "settings"))
	require.NoError(t, err)
	require.Equal(t, "weather-token|weather", string(settings))
	require.Equal(t, map[string]string{"global": "weather"}, stateFound(t, filepath.Join(out, "state.json")))
}

// TestCoordinatorRefusesCallWithoutNamespace proves RFC 003 criterion 37 and
// Spec 102 "Distributed Execution" for a call that names no namespace. A
// worker that holds a task of weather fetches the task's DAG through the
// coordinator with a call that names weather, and is refused one that
// names no namespace, which would address the default namespace's DAG of that
// name.
func TestCoordinatorRefusesCallWithoutNamespace(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	in.write(t, "dags/gpu.yaml", workerDAG(filepath.Join(markers, "default")))
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	_, port := startCoordinator(t, in)
	worker := startHandWorker(t, port, handWorker{id: "gpu-new", namespaces: true})
	weather := in.dagu.StartWithEnv(in.env, "start", "--namespace", "weather", "gpu")
	t.Cleanup(weather.Stop)

	task := worker.nextTask(t)
	require.Equal(t, weatherID, task.GetNamespace().GetNamespaceId())
	ack, err := worker.client.AckTaskClaim(t.Context(), &coordinatorv1.AckTaskClaimRequest{
		WorkerId: worker.id, ClaimToken: task.GetClaimToken(), AttemptKey: task.GetAttemptKey(),
	})
	require.NoError(t, err)
	require.True(t, ack.GetAccepted(), ack.GetError())
	caller := &coordinatorv1.CallerAttempt{WorkerId: worker.id, AttemptKey: task.GetAttemptKey(), AttemptId: task.GetAttemptId()}

	got, err := worker.client.GetDAG(t.Context(), &coordinatorv1.GetDAGRequest{
		Name: "gpu", Namespace: task.GetNamespace(), Caller: caller,
	})
	require.NoError(t, err)
	require.Contains(t, got.GetSpec(), strconv.Quote(filepath.Join(markers, "weather")))
	_, err = worker.client.GetDAG(t.Context(), &coordinatorv1.GetDAGRequest{Name: "gpu", Caller: caller})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
}

// TestOlderWorkerGetsDefaultTasks proves Spec 102 "Distributed Execution":
// the coordinator gives a worker of a Dagu version without namespaces, whose
// heartbeats and polls do not say it has them, no task of another namespace,
// which waits, and logs why, while it still gives the worker the
// default namespace's tasks.
func TestOlderWorkerGetsDefaultTasks(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	markers := t.TempDir()
	in.write(t, "dags/gpu.yaml", workerDAG(filepath.Join(markers, "default")))
	in.write(t, "namespaces/weather/gpu.yaml", workerDAG(filepath.Join(markers, "weather")))
	coordinator, port := startCoordinator(t, in)
	older := startOlderWorker(t, port)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Worker gets only tasks of the default namespace's own DAGs")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the coordinator did not log why")

	weather := in.dagu.StartWithEnv(in.env, "start", "--namespace", "weather", "gpu")
	t.Cleanup(weather.Stop)
	require.Eventually(t, func() bool {
		return strings.Contains(coordinator.Output(), "Holding dispatched task until a matching worker registers")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the weather run does not wait")

	defaultRun := in.dagu.StartWithEnv(in.env, "start", "gpu")
	t.Cleanup(defaultRun.Stop)
	task := older.nextTask(t)
	require.Equal(t, "gpu", task.GetTarget())
	require.Empty(t, task.GetNamespace().GetNamespaceId(), "the older worker got a task of another namespace")
}

// TestWorkerRefusesOlderCoordinator proves Spec 102 "Distributed
// Execution": a worker takes no task from a coordinator of a Dagu version
// without namespaces, whose answers do not say it serves them, and logs why.
func TestWorkerRefusesOlderCoordinator(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	worker := startWorker(t, in, startOlderCoordinator(t))
	require.Eventually(t, func() bool {
		return strings.Contains(worker.Output(), "Taking no task from a coordinator that answers without namespaces")
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the worker did not log why")
}

// gpuLabels are the labels of a hand-driven worker.
var gpuLabels = map[string]string{"gpu": "true"}

// handWorker is a worker labeled gpu that no dagu command runs: the test
// sends its heartbeats and polls, which say it has namespaces only when
// namespaces is set, as a worker of a Dagu version without namespaces does not.
type handWorker struct {
	client     coordinatorv1.CoordinatorServiceClient
	id         string
	namespaces bool
}

// startOlderWorker starts the heartbeats of a worker of a Dagu version
// without namespaces to the coordinator at port, which end with the test, and
// returns the worker.
func startOlderWorker(t *testing.T, port int) handWorker {
	t.Helper()
	return startHandWorker(t, port, handWorker{id: "gpu-old"})
}

// startHandWorker starts the heartbeats of worker to the coordinator at
// port, which end with the test, and returns the worker.
func startHandWorker(t *testing.T, port int, worker handWorker) handWorker {
	t.Helper()
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	worker.client = coordinatorv1.NewCoordinatorServiceClient(conn)
	ctx := t.Context()
	go func() {
		for {
			_, _ = worker.client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
				WorkerId: worker.id, Labels: gpuLabels, Namespaces: worker.namespaces,
			})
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
func (w handWorker) nextTask(t *testing.T) *coordinatorv1.Task {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for poll := 0; time.Now().Before(deadline); poll++ {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		resp, err := w.client.Poll(ctx, &coordinatorv1.PollRequest{
			WorkerId:   w.id,
			PollerId:   fmt.Sprintf("%s-%d", w.id, poll),
			Labels:     gpuLabels,
			Namespaces: w.namespaces,
		})
		cancel()
		if err == nil && resp.GetTask() != nil {
			return resp.GetTask()
		}
	}
	t.Fatalf("the coordinator offered worker %s no task", w.id)
	return nil
}

// olderCoordinator is a coordinator of a Dagu version without namespaces,
// which no dagu command runs: it is healthy and answers heartbeats and polls
// without saying it serves namespaces.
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
