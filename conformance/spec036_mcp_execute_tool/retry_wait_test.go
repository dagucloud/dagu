// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec036_mcp_execute_tool_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/test"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestExecuteQueuedRetryWait(t *testing.T) {
	th := test.Setup(t, test.WithBuiltExecutable())
	binary := th.Config.Paths.Executable
	for _, testCase := range []struct {
		name, selector string
		failUntil      int
		distributed    bool
		legacyWorker   bool
	}{
		{name: "local", selector: "worker_selector: local", failUntil: 1},
		{name: "distributed", selector: "worker_selector: {retry-test: 'yes'}", failUntil: 3, distributed: true},
		{name: "legacy_worker", selector: "worker_selector: {retry-test: 'yes'}", failUntil: 3, distributed: true, legacyWorker: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			legacy := os.Getenv("SPEC036_LEGACY_WORKER")
			if testCase.legacyWorker && legacy == "" {
				t.Skip("set SPEC036_LEGACY_WORKER to a pre-retry Dagu binary")
			}
			fixture := startRetryServices(t, binary)
			dagu, env := fixture.dagu, fixture.env
			const name = "queued_retry"
			const runID = "queued-retry-run"
			counter := dagu.ProjectPath("executions.txt")
			quoted := test.PosixQuote(test.ShellPath(counter))
			command := fmt.Sprintf("echo ran >> %[1]s; [ \"$(wc -l < %[1]s)\" -gt %[2]d ]", quoted, testCase.failUntil)
			definition := fmt.Sprintf("queue: retry_queue\n%s\nsteps:\n  - name: count\n    run: %q\n", testCase.selector, command)
			dagu.WriteFile(name+".yaml", definition)
			session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "retry-test", Version: "1"}, nil).
				Connect(mcptest.Context(t), &mcpsdk.StreamableClientTransport{Endpoint: fixture.baseURL + "/mcp", DisableStandaloneSSE: true}, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = session.Close() })

			var worker *harness.Process
			if testCase.distributed {
				worker = fixture.startWorker(t, "retry-worker-first", "yes")
			}
			dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, name+".yaml").ExpectExitCode(0)
			dagu.WaitForStatus(env, runID, name+".yaml", "Failed")
			before := requireAttemptID(t, readRun(t, session, name, runID, ""))
			wantExecutions := 2
			args := map[string]any{
				"action": "retry", "name": name, "dagRunId": runID,
				"wait": true, "waitTimeoutSeconds": 25,
			}
			if worker != nil {
				// Admit a direct step retry and preserve its original request
				// for a deterministic redelivery after the queue reuses its ID.
				cfg := &config.Config{}
				cfg.Paths.DAGRunsDir = fixture.runsDir
				repo := persisfile.NewDAGRunRepository(cfg)
				source, err := repo.FindAttempt(t.Context(), ir.NewDAGRunRef(name, runID))
				require.NoError(t, err)
				saved, err := source.ReadStatus(t.Context())
				require.NoError(t, err)
				previous, err := convert.DAGRunStatusToProto(saved)
				require.NoError(t, err)
				conn, err := grpc.NewClient(fixture.coordinator, grpc.WithTransportCredentials(insecure.NewCredentials()))
				require.NoError(t, err)
				t.Cleanup(func() { _ = conn.Close() })
				coordinator := coordinatorv1.NewCoordinatorServiceClient(conn)
				req := &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
					Target: name, DagRunId: runID, RootDagRunId: runID, RootDagRunName: name,
					Definition: definition, SourceFile: dagu.ProjectPath(name + ".yaml"),
					PreviousStatus: previous, AttemptId: "direct-count", Step: "count",
					Operation: coordinatorv1.Operation_OPERATION_RETRY, WorkerSelector: map[string]string{"retry-test": "yes"},
				}}
				receipt, err := coordinator.Dispatch(mcptest.Context(t), req)
				require.NoError(t, err)
				require.Equal(t, req.Task.AttemptId, receipt.GetAttemptId())
				dagu.WaitForStatus(env, runID, name+".yaml", "Failed")
				before = requireAttemptID(t, readRun(t, session, name, runID, ""))
				require.Equal(t, receipt.GetAttemptId(), before)
				count, err := os.ReadFile(counter)
				require.NoError(t, err)
				require.Len(t, strings.Fields(string(count)), 2)
				wantExecutions++
				worker.Stop()
				args["waitTimeoutSeconds"] = 1
				result := callExecute(t, session, args)
				require.False(t, result.IsError, "%+v", result.StructuredContent)
				timeout := mcptest.StructuredMap(t, result)
				require.Equal(t, false, timeout["completed"])
				require.NotContains(t, timeout, "run")
				require.Contains(t, result.Content[0].(*mcpsdk.TextContent).Text, "within 1s")
				pending := readRun(t, session, name, runID, "")
				require.Equal(t, "queued", pending["statusLabel"])
				require.Equal(t, before, requireAttemptID(t, pending))
				late, err := coordinator.Dispatch(mcptest.Context(t), req)
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
				require.Nil(t, late)
				if testCase.legacyWorker {
					fixture.dagu = dagu.WithBinary(legacy)
				}
				worker = fixture.startWorker(t, "retry-worker-next", "yes")
				dagu.WaitForStatus(env, runID, name+".yaml", "Failed")
				require.Equal(t, before, requireAttemptID(t, readRun(t, session, name, runID, "")))
				count, err = os.ReadFile(counter)
				require.NoError(t, err)
				require.Len(t, strings.Fields(string(count)), 3)
				wantExecutions++
				args["waitTimeoutSeconds"] = 25
			}
			result := callExecute(t, session, args)
			require.False(t, result.IsError, "%+v", result.StructuredContent)
			out := mcptest.StructuredMap(t, result)
			require.Equal(t, true, out["completed"], "%+v", out)
			run := out["run"].(map[string]any)
			require.Equal(t, "succeeded", run["statusLabel"])
			if testCase.distributed {
				require.Equal(t, before, requireAttemptID(t, run))
			} else {
				require.NotEqual(t, before, requireAttemptID(t, run))
			}
			count, err := os.ReadFile(counter)
			require.NoError(t, err)
			require.Len(t, strings.Fields(string(count)), wantExecutions)
			require.NotEmpty(t, run["queuedAt"])
			if testCase.legacyWorker {
				// Only queued retries carry a generation that identifies a
				// tokenless legacy report. Direct retries need a current worker.
				worker.Stop()
				fixture.dagu = dagu
				fixture.startWorker(t, "retry-worker-direct", "yes")
			}
			args["stepName"] = "count"
			direct := callExecute(t, session, args)
			require.False(t, direct.IsError, "%+v", direct.StructuredContent)
			directOut := mcptest.StructuredMap(t, direct)
			require.Equal(t, true, directOut["completed"])
			directRun := directOut["run"].(map[string]any)
			require.NotEqual(t, requireAttemptID(t, run), requireAttemptID(t, directRun))
			require.Empty(t, directRun["queuedAt"])
			count, err = os.ReadFile(counter)
			require.NoError(t, err)
			require.Len(t, strings.Fields(string(count)), wantExecutions+1)
		})
	}
}

// Two requests already read the same terminal snapshot before the first has
// been admitted. Submit both to the real coordinator, then start a worker that
// can run only the new dispatch.
func TestExecuteHeldRetryReceipts(t *testing.T) {
	binary := test.Setup(t, test.WithBuiltExecutable()).Config.Paths.Executable
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprintf("nested=%t", nested), func(t *testing.T) {
			fixture := startRetryServices(t, binary)
			dagu := fixture.dagu
			const name = "held_retry"
			const runID = "held-retry-run"
			a, b := dagu.ProjectPath("a.txt"), dagu.ProjectPath("b.txt")
			steps := fmt.Sprintf("type: graph\nsteps:\n  - name: a\n    run: %q\n  - name: b\n    run: %q\n",
				"echo ran >> "+test.PosixQuote(test.ShellPath(a)), "echo ran >> "+test.PosixQuote(test.ShellPath(b)))
			selector := "worker_selector: {retry-test: seed}\n"
			definition := selector + steps
			if nested {
				definition = selector + "steps:\n  - name: invoke\n    action: dag.run\n    with:\n      dag: inner\n---\nname: inner\nworker_selector: {retry-test: child}\n" + steps
				fixture.startWorker(t, "child-worker", "child")
			}
			dagu.WriteFile(name+".yaml", definition)
			fixture.startWorker(t, "seed-worker", "seed")
			dagu.RunWithEnv(fixture.env, "enqueue", "--run-id="+runID, name+".yaml").ExpectExitCode(0)
			dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Succeeded")

			cfg := &config.Config{}
			cfg.Paths.DAGRunsDir = fixture.runsDir
			repo := persisfile.NewDAGRunRepository(cfg)
			source, err := repo.FindAttempt(t.Context(), ir.NewDAGRunRef(name, runID))
			require.NoError(t, err)
			saved, err := source.ReadStatus(t.Context())
			require.NoError(t, err)
			snapshot, err := convert.DAGRunStatusToProto(saved)
			require.NoError(t, err)
			conn, err := grpc.NewClient(fixture.coordinator, grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			coordinator := coordinatorv1.NewCoordinatorServiceClient(conn)
			request := func(requestID, step string) (*coordinatorv1.DispatchResponse, error) {
				t.Helper()
				task := &coordinatorv1.Task{Target: name, DagRunId: runID, Definition: definition,
					RootDagRunId: runID, RootDagRunName: name,
					SourceFile: dagu.ProjectPath(name + ".yaml"), PreviousStatus: snapshot, AttemptId: requestID,
					Operation: coordinatorv1.Operation_OPERATION_RETRY, Step: step, WorkerSelector: map[string]string{"retry-test": "retry"}}
				if nested {
					require.Len(t, saved.Nodes, 1)
					require.Len(t, saved.Nodes[0].SubRuns, 1)
					task.Step = "invoke"
					task.RetryPath = (dagrun.RetryPath{
						Hops: []dagrun.RetryHop{{Step: "invoke", RunID: saved.Nodes[0].SubRuns[0].DAGRunID}}, Step: step,
					}).Encode()
				}
				return coordinator.Dispatch(mcptest.Context(t), &coordinatorv1.DispatchRequest{Task: task})
			}
			first, err := request("request-a", "a")
			require.NoError(t, err)
			require.Equal(t, "request-a", first.GetAttemptId())
			dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Queued")
			redelivery, err := request("request-a", "a")
			require.NoError(t, err)
			require.Equal(t, first.GetAttemptId(), redelivery.GetAttemptId())
			conflict, err := request("request-b", "b")
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.Nil(t, conflict)

			fixture.startWorker(t, "retry-worker", "retry")
			dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Succeeded")
			latest, err := repo.FindAttempt(t.Context(), saved.DAGRun())
			require.NoError(t, err)
			require.Equal(t, first.GetAttemptId(), latest.ID())
			for _, file := range []struct {
				path  string
				count int
			}{{a, 2}, {b, 1}} {
				lines, err := os.ReadFile(file.path)
				require.NoError(t, err)
				require.Len(t, strings.Fields(string(lines)), file.count, file.path)
			}
		})
	}
}

type retryServices struct {
	dagu        *harness.Runner
	env         []string
	baseURL     string
	coordinator string
	runsDir     string
	dataDir     string
	stop        func()
}

func startRetryServices(t *testing.T, binary string) retryServices {
	t.Helper()
	dagu := harness.NewRunner(t).WithBinary(binary)
	home := t.TempDir()
	runsDir := filepath.Join(home, "runs")
	env := []string{"DAGU_HOME=" + home, "DAGU_CHECK_UPDATES=false", "DAGU_PEER_INSECURE=true",
		"DAGU_DAG_RUNS_DIR=" + runsDir, "DAGU_DAGS_DIR=" + dagu.ProjectPath(".")}
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("queues:\n  enabled: true\n  config:\n    - name: retry_queue\n      max_active_runs: 1\n"), 0o600))
	return launchRetryServices(t, retryServices{dagu: dagu, env: env, runsDir: runsDir, dataDir: filepath.Join(home, "data")})
}

func launchRetryServices(t *testing.T, fixture retryServices) retryServices {
	t.Helper()
	httpPort := harness.FreePort(t)
	coordinatorPort := harness.FreePort(t)
	services := fixture.dagu.StartWithEnv(fixture.env, "start-all",
		"--host=127.0.0.1", fmt.Sprintf("--port=%d", httpPort),
		"--coordinator.host=127.0.0.1", "--coordinator.advertise=127.0.0.1", fmt.Sprintf("--coordinator.port=%d", coordinatorPort))
	t.Cleanup(func() {
		if t.Failed() {
			services.Stop()
			t.Log(services.FailureOutput())
		}
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	client := &http.Client{Timeout: time.Second}
	require.Eventually(t, func() bool {
		resp, err := client.Get(baseURL + "/api/v1/health")
		if err != nil {
			return false
		}
		return resp.Body.Close() == nil && resp.StatusCode == http.StatusOK
	}, harness.WaitTimeout(t), 100*time.Millisecond)
	fixture.baseURL = baseURL
	fixture.coordinator = fmt.Sprintf("127.0.0.1:%d", coordinatorPort)
	fixture.stop = services.Stop
	return fixture
}

func (f retryServices) startWorker(t *testing.T, id, label string) *harness.Process {
	t.Helper()
	worker := f.dagu.StartWithEnv(f.env, "worker", "--worker.id="+id,
		"--worker.max-active-runs=1", "--worker.health-port=0", "--worker.labels=retry-test="+label,
		"--worker.coordinators="+f.coordinator)
	t.Cleanup(func() {
		if t.Failed() {
			worker.Stop()
			t.Log(worker.FailureOutput())
		}
	})
	return worker
}

func TestQueuedRetryReportReplay(t *testing.T) {
	binary := test.Setup(t, test.WithBuiltExecutable()).Config.Paths.Executable
	fixture := startRetryServices(t, binary)
	dagu := fixture.dagu
	marker := dagu.ProjectPath("progress")
	name, runID := "redelivery", "lost-reply-run"
	command := fmt.Sprintf("echo hit >> %[1]s; if [ ! -f %[1]s.first ]; then exit 1; fi; echo next > %[1]s.next; while [ ! -f %[1]s.release ]; do sleep 0.1; done; echo finished > %[1]s.done", test.PosixQuote(test.ShellPath(marker)))
	definition := fmt.Sprintf("queue: retry_queue\nworker_selector: {retry-test: 'yes'}\nsteps:\n  - name: count\n    run: %q\n", command)
	dagu.WriteFile(name+".yaml", definition)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "review", Version: "1"}, nil).Connect(mcptest.Context(t), &mcpsdk.StreamableClientTransport{Endpoint: fixture.baseURL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	worker := fixture.startWorker(t, "test-worker", "yes")
	defer worker.Stop()
	dagu.RunWithEnv(fixture.env, "enqueue", "--run-id="+runID, name+".yaml").ExpectExitCode(0)
	dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Failed")
	args := map[string]any{"action": "retry", "name": name, "dagRunId": runID, "wait": true, "waitTimeoutSeconds": 20}
	first := callExecute(t, session, args)
	require.False(t, first.IsError, "%v", first.StructuredContent)
	firstOut := mcptest.StructuredMap(t, first)
	require.Equal(t, "failed", firstOut["statusLabel"])
	firstRun := firstOut["run"].(map[string]any)
	t.Logf("first attempt=%s queuedAt=%v status=%v", requireAttemptID(t, firstRun), firstRun["queuedAt"], firstOut["statusLabel"])
	cfg := &config.Config{}
	cfg.Paths.DAGRunsDir = fixture.runsDir
	repo := persisfile.NewDAGRunRepository(cfg)
	lookup := func() (*ir.DAGRunStatus, error) {
		a, err := repo.FindAttempt(t.Context(), ir.NewDAGRunRef(name, runID))
		if err != nil {
			return nil, err
		}
		return a.ReadStatusUncached(t.Context())
	}
	read := func() *ir.DAGRunStatus {
		t.Helper()
		saved, err := lookup()
		require.NoError(t, err)
		return saved
	}
	prior := read()
	wire, err := convert.DAGRunStatusToProto(prior)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, prior.Status)
	require.NoError(t, os.WriteFile(marker+".first", []byte(prior.QueuedAt), 0600))
	conn, err := grpc.NewClient(fixture.coordinator, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	rpc := coordinatorv1.NewCoordinatorServiceClient(conn)
	ch := make(chan *mcpsdk.CallToolResult, 1)
	ctx := mcptest.Context(t)
	go func() {
		out, _ := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "dagu_execute", Arguments: args})
		ch <- out
	}()
	require.Eventually(t, func() bool {
		if _, err := os.Stat(marker + ".next"); err != nil {
			return false
		}
		saved, err := lookup()
		return err == nil && saved.Status == ir.Running
	}, 15*time.Second, 75*time.Millisecond)
	next := read()
	t.Logf("prior worker=%s id=%s generation=%q state=%v; now worker=%s id=%s generation=%q state=%v", prior.WorkerID, prior.AttemptID, prior.QueuedAt, prior.Status, next.WorkerID, next.AttemptID, next.QueuedAt, next.Status)
	require.Equal(t, prior.AttemptID, next.AttemptID)
	require.NotEqual(t, prior.QueuedAt, next.QueuedAt)
	require.Equal(t, prior.WorkerID, next.WorkerID)
	require.Equal(t, prior.AttemptKey, next.AttemptKey)
	replay, err := rpc.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: "test-worker", Status: wire})
	require.NoError(t, err)
	require.False(t, replay.GetAccepted(), replay.GetError())
	require.Equal(t, ir.Running, read().Status)
	require.Equal(t, next.ClaimToken, read().ClaimToken)
	require.NotEmpty(t, prior.ClaimToken)
	require.NotEqual(t, prior.ClaimToken, next.ClaimToken)
	select {
	case <-ch:
		t.Fatal("the retry waiter returned during the new execution")
	default:
	}
	require.NoError(t, os.WriteFile(marker+".release", nil, 0600))
	select {
	case second := <-ch:
		require.NotNil(t, second)
		require.False(t, second.IsError)
		secondOut := mcptest.StructuredMap(t, second)
		require.Equal(t, true, secondOut["completed"])
		require.Equal(t, "succeeded", secondOut["statusLabel"])
	case <-ctx.Done():
		t.Fatal("the new execution did not finish")
	}
	require.FileExists(t, marker+".done")
	lines, err := os.ReadFile(marker)
	require.NoError(t, err)
	require.Len(t, strings.Fields(string(lines)), 3)
}
