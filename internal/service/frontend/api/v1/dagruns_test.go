// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startResumeQueue runs the scheduler's queue consumer against the API stores.
func startResumeQueue(t *testing.T, server test.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(server.Context)
	processor := scheduler.NewQueueProcessor(server.QueueStore, server.DAGRunRepository, server.ProcRepository,
		scheduler.NewDAGExecutor(nil, server.SubCmdBuilder, server.Config.DefaultExecMode, server.Config.Paths.BaseConfig),
		server.Config.Queues,
	)
	watcher := server.QueueStore.QueueWatcher(ctx)
	notify, err := watcher.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		cancel()
		processor.Stop()
		watcher.Stop(server.Context)
	})
	processor.Start(ctx, notify)
}

func dagRunEventuallyTimeout(base time.Duration) time.Duration {
	if runtime.GOOS == "windows" {
		return base * 24
	}
	// A loaded CI host can stall a single command for over ten seconds.
	return max(base, 30*time.Second)
}

func dagRunSyncTimeoutSeconds() int {
	if runtime.GOOS == "windows" {
		return 120
	}
	return 30
}

func holdUntilFileExistsCommand(path string) string {
	return test.ForOS(
		fmt.Sprintf("while [ ! -f %s ]; do\n  sleep 0.05\ndone", test.PosixQuote(path)),
		fmt.Sprintf("while (-not (Test-Path %s)) {\n  Start-Sleep -Milliseconds 50\n}", test.PowerShellQuote(path)),
	)
}

func newHoldFile(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() {
		_ = os.WriteFile(path, []byte("release"), 0o600)
	})
	return path
}

func releaseHoldFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte("release"), 0o600))
}

func waitForDAGRunStatus(
	t *testing.T,
	server test.Server,
	dagName string,
	dagRunID string,
	timeout time.Duration,
	predicate func(*ir.DAGRunStatus) bool,
) *ir.DAGRunStatus {
	t.Helper()

	dag := &ir.DAG{Name: dagName}
	var status *ir.DAGRunStatus
	var readErr error
	if !assert.Eventually(t, func() bool {
		current, err := server.DAGRunMgr.GetCurrentStatus(server.Context, dag, dagRunID)
		if err != nil || current == nil {
			readErr = err
			return false
		}
		status = current
		return predicate(current)
	}, dagRunEventuallyTimeout(timeout), 50*time.Millisecond) {
		t.Fatalf("run %s of %s did not reach the expected status: %s", dagRunID, dagName, describeRun(status, readErr))
	}

	return status
}

// describeRun tells where a run stopped, for a failed wait: its status, its
// error, and the end of its log, or why no status could be read.
func describeRun(status *ir.DAGRunStatus, readErr error) string {
	if status == nil {
		return fmt.Sprintf("no status (%v)", readErr)
	}
	text := fmt.Sprintf("status %s, error %q", status.Status, status.Error)
	if data, err := os.ReadFile(status.Log); err == nil {
		const tail = 4096
		if len(data) > tail {
			data = data[len(data)-tail:]
		}
		text += "\nlog:\n" + string(data)
	}
	return text
}

func waitForStoredDAGRunStatus(
	t *testing.T,
	server test.Server,
	dagName string,
	dagRunID string,
	timeout time.Duration,
	predicate func(*ir.DAGRunStatus) bool,
) *ir.DAGRunStatus {
	t.Helper()

	ref := ir.NewDAGRunRef(dagName, dagRunID)
	paths, err := server.Config.NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	var status *ir.DAGRunStatus
	require.Eventually(t, func() bool {
		// Create the repository inside the poll so attempt discovery can observe a
		// retry/resume attempt created after polling starts.
		repository := testutil.NewFileDAGRunRepository(
			paths.DAGRunsDir,
			persis.DAGRunRepositoryOptions{
				LatestStatusToday: server.Config.Server.LatestStatusToday,
				Location:          server.Config.Core.Location,
			},
		)
		attempt, err := repository.FindAttempt(server.Context, ref)
		if err != nil {
			return false
		}
		current, err := attempt.ReadStatus(server.Context)
		if err != nil || current == nil {
			return false
		}
		status = current
		return predicate(current)
	}, dagRunEventuallyTimeout(timeout), 50*time.Millisecond)

	return status
}

func waitForStoredSubDAGRunStatus(
	t *testing.T,
	server test.Server,
	root ir.DAGRunRef,
	subDAGRunID string,
	timeout time.Duration,
	predicate func(*ir.DAGRunStatus) bool,
) *ir.DAGRunStatus {
	t.Helper()

	var status *ir.DAGRunStatus
	require.Eventually(t, func() bool {
		repository := testutil.NewFileDAGRunRepository(
			server.Config.Paths.DAGRunsDir,
			persis.DAGRunRepositoryOptions{
				LatestStatusToday: server.Config.Server.LatestStatusToday,
				Location:          server.Config.Core.Location,
			},
		)
		attempt, err := repository.FindSubAttempt(server.Context, root, subDAGRunID)
		if err != nil {
			return false
		}
		current, err := attempt.ReadStatus(server.Context)
		if err != nil || current == nil {
			return false
		}
		status = current
		return predicate(current)
	}, dagRunEventuallyTimeout(timeout), 50*time.Millisecond)

	return status
}

func hasNodeWithStatus(status *ir.DAGRunStatus, stepName string, nodeStatus ir.NodeStatus) bool {
	if status == nil {
		return false
	}

	for _, node := range status.Nodes {
		if node.Step.Name == stepName && node.Status == nodeStatus {
			return true
		}
	}

	return false
}

func findNodeByName(status *ir.DAGRunStatus, stepName string) *ir.Node {
	if status == nil {
		return nil
	}
	for _, node := range status.Nodes {
		if node.Step.Name == stepName {
			return node
		}
	}
	return nil
}

func requireNodeByName(t *testing.T, status *ir.DAGRunStatus, stepName string) *ir.Node {
	t.Helper()

	node := findNodeByName(status, stepName)
	if node != nil {
		return node
	}

	require.Failf(t, "node not found", "step %q not found", stepName)
	return nil
}

func hasRunProcessIdentity(status *ir.DAGRunStatus) bool {
	return status.PID > 0 && status.PIDStartedAt > 0
}

func postJSONWithConservativeTransport(t *testing.T, server test.Server, path string, body any) (int, []byte) {
	t.Helper()

	payload, err := json.Marshal(body)
	require.NoError(t, err, "failed to marshal request body")

	transport := &http.Transport{
		DisableCompression: true,
		DisableKeepAlives:  true,
	}
	t.Cleanup(transport.CloseIdleConnections)

	client := &http.Client{Transport: transport}
	req, err := http.NewRequest(
		http.MethodPost,
		fmt.Sprintf("http://%s:%d%s", server.Config.Server.Host, server.Config.Server.Port, path),
		bytes.NewReader(payload),
	)
	require.NoError(t, err, "failed to build POST request")

	req.Close = true
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Connection", "close")
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	require.NoError(t, err, "failed to make POST request")
	defer func() {
		_ = resp.Body.Close()
	}()

	responseBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err, "failed to read response body")

	return resp.StatusCode, responseBody
}

func syncSuccessDagSpec() string {
	if runtime.GOOS == "windows" {
		return `steps:
  - name: echo-step
    run: "echo hello sync"
    with:
      shell: cmd`
	}

	return `steps:
  - name: echo-step
    run: "echo hello sync"`
}

func TestGetDAGRunSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	const dagName = "spec_test_dag"
	const dagRunID = "spec-test-run"

	dagSpec := `params:
  - TIER: gold
env:
  - REGION: us
steps:
  - name: main
    run: "echo spec_test"`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	dag, err := server.DAGRepository.GetDetails(server.Context, dagName, persis.DAGLoadOptions{})
	require.NoError(t, err)
	seedLatestDAGRunStatus(t, server, dag, dagRunID, ir.Succeeded, seedDAGRunStatusOptions{})

	specResp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", dagName, dagRunID),
	).ExpectStatus(http.StatusOK).Send(t)

	var specBody api.GetDAGRunSpec200JSONResponse
	specResp.Unmarshal(t, &specBody)
	require.NotEmpty(t, specBody.Spec)
	require.Contains(t, specBody.Spec, "echo spec_test")
	// The stored DAG of a run keeps no env; the scope still names it.
	require.NotNil(t, specBody.ReferenceScope)
	require.Len(t, specBody.ReferenceScope.Params, 1)
	require.Equal(t, "TIER", specBody.ReferenceScope.Params[0].Name)
	require.Len(t, specBody.ReferenceScope.Env, 1)
	require.Equal(t, "REGION", specBody.ReferenceScope.Env[0].Name)

	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", "non_existent_dag", dagRunID),
	).ExpectStatus(http.StatusNotFound).Send(t)
}

// A spec without a type key runs with the base config's type. The response
// carries that type, since the spec text alone does not show it.
func TestGetDAGRunSpecBaseType(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte("type: chain\n"), 0o600))
	const dagName = "spec_base_type_dag"
	const dagRunID = "spec-base-type-run"

	dagSpec := `steps:
  - id: first
    run: echo first
  - id: second
    run: echo second`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	dag, err := server.DAGRepository.GetDetails(server.Context, dagName, persis.DAGLoadOptions{})
	require.NoError(t, err)
	seedLatestDAGRunStatus(t, server, dag, dagRunID, ir.Succeeded, seedDAGRunStatusOptions{})

	var specBody api.GetDAGRunSpec200JSONResponse
	server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", dagName, dagRunID),
	).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &specBody)
	require.NotContains(t, specBody.Spec, "type:")
	require.NotNil(t, specBody.Type)
	require.Equal(t, api.DAGTypeChain, *specBody.Type)
}

func TestLogPageLimits(t *testing.T) {
	t.Parallel()
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%t", strict), func(t *testing.T) {
			t.Parallel()
			server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
				cfg.Server.StrictValidation = strict
			}))
			logPath := filepath.Join(t.TempDir(), "output.log")
			require.NoError(t, os.WriteFile(logPath, []byte(strings.Repeat("line\n", 20000)), 0o600))
			dag := &ir.DAG{Name: "log-limits", Steps: []ir.Step{{Name: "main"}}}
			root := ir.NewDAGRunRef(dag.Name, "root")
			for _, runID := range []string{root.ID, "child"} {
				opts := persis.DAGRunCreateAttemptOptions{}
				if runID != root.ID {
					opts.RootDAGRun = root
				}
				attempt, err := server.DAGRunRepository.CreateAttempt(server.Context, dag, time.Now(), runID, opts)
				require.NoError(t, err)
				status := ir.InitialStatus(dag)
				status.DAGRunID = runID
				status.AttemptID = attempt.ID()
				status.Root = root
				status.Log = logPath
				status.Nodes[0].Stdout = logPath
				if runID == root.ID {
					status.Nodes[0].SubRuns = []ir.SubDAGRun{{DAGRunID: "child", DAGName: dag.Name}}
				}
				require.NoError(t, attempt.Open(server.Context))
				require.NoError(t, attempt.Write(server.Context, status))
				require.NoError(t, attempt.Close(server.Context))
			}

			for _, path := range []string{
				"/log",
				"/steps/main/log",
				"/sub-dag-runs/child/log",
				"/sub-dag-runs/child/steps/main/log",
			} {
				t.Run(path, func(t *testing.T) {
					for _, param := range []string{"head", "tail", "limit"} {
						for _, count := range []int{-1, 0, 1, 10000, 10001, 100000} {
							t.Run(fmt.Sprintf("%s=%d", param, count), func(t *testing.T) {
								want := http.StatusBadRequest
								if count >= 1 && count <= 10000 {
									want = http.StatusOK
								}
								resp := server.Client().Get(fmt.Sprintf(
									"/api/v1/dag-runs/%s/%s%s?remoteNode=local&stream=stdout&%s=%d", dag.Name, root.ID, path, param, count,
								)).ExpectStatus(want).Send(t)
								if want == http.StatusOK {
									var body api.GetDAGRunLog200JSONResponse
									resp.Unmarshal(t, &body)
									require.NotNil(t, body.LineCount)
									require.Equal(t, count, *body.LineCount)
									require.Len(t, strings.Split(body.Content, "\n"), count)
								}
							})
						}
					}
				})
			}
		})
	}
}

func TestStepLogStream(t *testing.T) {
	t.Parallel()
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%t", strict), func(t *testing.T) {
			t.Parallel()
			server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
				cfg.Server.StrictValidation = strict
			}))
			logDir := t.TempDir()
			stdout := filepath.Join(logDir, "stdout.log")
			stderr := filepath.Join(logDir, "stderr.log")
			require.NoError(t, os.WriteFile(stdout, []byte("stdout"), 0o600))
			require.NoError(t, os.WriteFile(stderr, []byte("stderr"), 0o600))

			dag := &ir.DAG{Name: "step-log-stream", Steps: []ir.Step{{Name: "main"}}}
			root := ir.NewDAGRunRef(dag.Name, "root")
			for _, runID := range []string{root.ID, "child"} {
				opts := persis.DAGRunCreateAttemptOptions{}
				if runID != root.ID {
					opts.RootDAGRun = root
				}
				attempt, err := server.DAGRunRepository.CreateAttempt(server.Context, dag, time.Now(), runID, opts)
				require.NoError(t, err)
				status := ir.InitialStatus(dag)
				status.DAGRunID = runID
				status.AttemptID = attempt.ID()
				status.Root = root
				status.Nodes[0].Stdout = stdout
				status.Nodes[0].Stderr = stderr
				if runID == root.ID {
					status.Nodes[0].SubRuns = []ir.SubDAGRun{{DAGRunID: "child", DAGName: dag.Name}}
				}
				require.NoError(t, attempt.Open(server.Context))
				require.NoError(t, attempt.Write(server.Context, status))
				require.NoError(t, attempt.Close(server.Context))
			}

			for _, path := range []string{
				"/steps/main/log",
				"/sub-dag-runs/child/steps/main/log",
			} {
				t.Run(path, func(t *testing.T) {
					for _, tc := range []struct {
						name    string
						query   string
						content string
					}{
						{name: "omitted", content: "stdout"},
						{name: "stdout", query: "?stream=stdout", content: "stdout"},
						{name: "stderr", query: "?stream=stderr", content: "stderr"},
						{name: "false", query: "?stream=false", content: "stdout"},
					} {
						t.Run(tc.name, func(t *testing.T) {
							want := http.StatusOK
							// Strict validation rejects values outside the stream enum.
							if strict && tc.name == "false" {
								want = http.StatusBadRequest
							}
							resp := server.Client().Get(fmt.Sprintf(
								"/api/v1/dag-runs/%s/%s%s%s", dag.Name, root.ID, path, tc.query,
							)).ExpectStatus(want).Send(t)
							if want == http.StatusOK {
								var body api.GetDAGRunStepLog200JSONResponse
								resp.Unmarshal(t, &body)
								assert.Equal(t, tc.content, body.Content)
							}
						})
					}
				})
			}
		})
	}
}

func readLogArchive(t *testing.T, body string) map[string]string {
	t.Helper()
	archive, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	logs := make(map[string]string)
	for _, entry := range archive.File {
		reader, err := entry.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.NoError(t, reader.Close())
		require.NotContains(t, logs, entry.Name)
		logs[entry.Name] = string(content)
	}
	return logs
}

// getLogDownload fetches a single log attachment and returns its content.
func getLogDownload(t *testing.T, server test.Server, path, filename string) string {
	t.Helper()
	resp := server.Client().Get(path).ExpectStatus(http.StatusOK).Send(t)
	require.Equal(t, "text/plain", resp.Response.Header().Get("Content-Type"))
	require.Equal(t, fmt.Sprintf("attachment; filename=%q", filename), resp.Response.Header().Get("Content-Disposition"))
	return resp.Body
}

func postLogForm(t *testing.T, server test.Server, path, token string) (int, http.Header, string) {
	t.Helper()
	endpoint := fmt.Sprintf("http://%s:%d%s", server.Config.Server.Host, server.Config.Server.Port, path)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.PostForm(endpoint, url.Values{"token": {token}})
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(body)
}

func TestStepLogFormAuth(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) { cfg.Server.StrictValidation = true })
	token := getAdminToken(t, server)
	for _, path := range []string{
		"/api/v1/dag-runs/missing/run/steps/log/download",
		"/api/v1/dag-runs/missing/run/sub-dag-runs/child/steps/log/download",
	} {
		code, _, _ := postLogForm(t, server, path+"?token="+url.QueryEscape(token), "")
		assert.Equal(t, http.StatusUnauthorized, code)
		for _, credential := range []string{"", "invalid", token} {
			code, _, body := postLogForm(t, server, path, credential)
			if credential != token {
				assert.Contains(t, body, "Unauthorized")
			}
			want := http.StatusUnauthorized
			if credential == token {
				want = http.StatusNotFound
			}
			assert.Equal(t, want, code)
		}
	}
	code, _, _ := postLogForm(t, server, "/api/v1/dags", token)
	assert.Equal(t, http.StatusUnauthorized, code)

	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: "private"}).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	seedLatestDAGRunStatus(t, server, &ir.DAG{Name: "saved", Labels: ir.NewLabels([]string{"workspace=private"})}, "run", ir.Succeeded, seedDAGRunStatusOptions{})
	path := "/api/v1/dag-runs/saved/run/steps/log/download"
	code, _, body := postLogForm(t, server, path, token)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, readLogArchive(t, body))

	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{Name: "other"}).
		WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	keyRequest := newCreateAPIKeyRequest("other-workspace", api.UserRoleViewer)
	keyRequest.WorkspaceAccess = &api.WorkspaceAccess{All: false, Grants: []api.WorkspaceGrant{{Workspace: "other", Role: api.UserRoleViewer}}}
	var key api.CreateAPIKeyResponse
	server.Client().Post("/api/v1/api-keys", keyRequest).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &key)
	code, _, _ = postLogForm(t, server, path, key.Key)
	assert.Equal(t, http.StatusNotFound, code)
}

func TestDownloadDAGRunStepLogs(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	const dagName = "step_logs_dag"

	firstCommand := test.JoinShellCommands(
		test.Output("out-first"),
		test.Stderr("err-first"),
	)
	secondCommand := test.Output("out-second")
	dagSpec := fmt.Sprintf(`steps:
  - name: first
    run: |
%s
  - name: second
    depends: [first]
    run: %q
`, indentCommandBlock(firstCommand, 6), secondCommand)

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	status := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	resp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/log/download", dagName, startBody.DagRunId),
	).ExpectStatus(http.StatusOK).Send(t)

	disposition := resp.Response.Header().Get("Content-Disposition")
	require.Contains(t, disposition, "attachment")
	require.Contains(t, disposition, fmt.Sprintf("%s-%s-steps.zip", dagName, startBody.DagRunId))

	require.Equal(t, "application/zip", resp.Response.Header().Get("Content-Type"))
	logs := readLogArchive(t, resp.Body)
	assert.Contains(t, logs["001-first/stdout.log"], "out-first")
	assert.Contains(t, logs["001-first/stderr.log"], "err-first")
	assert.Contains(t, logs["002-second/stdout.log"], "out-second")
	code, headers, body := postLogForm(t, server,
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/log/download", dagName, startBody.DagRunId), "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, disposition, headers.Get("Content-Disposition"))
	require.Equal(t, logs, readLogArchive(t, body))

	runPath := fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, startBody.DagRunId)
	filePrefix := fmt.Sprintf("%s-%s", dagName, startBody.DagRunId)
	assert.NotEmpty(t, getLogDownload(t, server, runPath+"/log/download", filePrefix+"-scheduler.log"))
	assert.Equal(t, logs["001-first/stdout.log"], getLogDownload(t, server, runPath+"/steps/first/log/download", filePrefix+"-first-stdout.log"))
	assert.Equal(t, logs["001-first/stderr.log"], getLogDownload(t, server, runPath+"/steps/first/log/download?stream=stderr", filePrefix+"-first-stderr.log"))
	_ = server.Client().Get(runPath + "/steps/missing/log/download").ExpectStatus(http.StatusNotFound).Send(t)
	require.NoError(t, os.Remove(status.Nodes[1].Stdout))
	_ = server.Client().Get(runPath + "/steps/second/log/download").ExpectStatus(http.StatusNotFound).Send(t)

	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/log/download", dagName, "non_existent_run"),
	).ExpectStatus(http.StatusNotFound).Send(t)
	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/log/download", "non_existent_dag", startBody.DagRunId),
	).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestDownloadSubDAGRunStepLogs(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	const dagName = "step_logs_sub_dag"
	childCommand := test.JoinShellCommands(
		test.Output("sub-out"),
		test.Stderr("sub-err"),
	)

	dagSpec := fmt.Sprintf(`steps:
  - name: call_child
    action: dag.run
    with:
      dag: child_dag

---

name: child_dag
steps:
  - name: child_step
    run: |
%s`, indentCommandBlock(childCommand, 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	status := waitForDAGRunStatus(t, server, dagName, startBody.DagRunId, 30*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				len(status.Nodes) == 1 &&
				len(status.Nodes[0].SubRuns) == 1
		},
	)
	subDAGRunID := status.Nodes[0].SubRuns[0].DAGRunID

	var resp *test.Response
	require.Eventually(t, func() bool {
		resp = server.Client().Get(
			fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/log/download",
				dagName, startBody.DagRunId, subDAGRunID),
		).Send(t)
		return resp.Response.StatusCode() == http.StatusOK
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	disposition := resp.Response.Header().Get("Content-Disposition")
	require.Contains(t, disposition, "attachment")
	require.Contains(t, disposition, fmt.Sprintf("%s-%s-sub-%s-steps.zip", dagName, startBody.DagRunId, subDAGRunID))
	require.Equal(t, "application/zip", resp.Response.Header().Get("Content-Type"))
	logs := readLogArchive(t, resp.Body)
	assert.Contains(t, logs["001-child_step/stdout.log"], "sub-out")
	assert.Contains(t, logs["001-child_step/stderr.log"], "sub-err")
	for name := range logs {
		assert.True(t, strings.HasPrefix(name, "001-child_step/"))
	}

	subPath := fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s", dagName, startBody.DagRunId, subDAGRunID)
	filePrefix := fmt.Sprintf("%s-%s-sub-%s", dagName, startBody.DagRunId, subDAGRunID)
	assert.Equal(t, logs["001-child_step/stdout.log"], getLogDownload(t, server, subPath+"/steps/child_step/log/download", filePrefix+"-child_step-stdout.log"))
	assert.Equal(t, logs["001-child_step/stderr.log"], getLogDownload(t, server, subPath+"/steps/child_step/log/download?stream=stderr", filePrefix+"-child_step-stderr.log"))
	_ = server.Client().Get(subPath + "/steps/missing/log/download").ExpectStatus(http.StatusNotFound).Send(t)
	subAttempt, err := server.DAGRunRepository.FindSubAttempt(server.Context, ir.NewDAGRunRef(dagName, startBody.DagRunId), subDAGRunID)
	require.NoError(t, err)
	subStatus, err := subAttempt.ReadStatus(server.Context)
	require.NoError(t, err)
	// Local in-process sub-DAG runs record a scheduler log path without writing to it.
	require.NoError(t, os.WriteFile(subStatus.Log, []byte("sub scheduler"), 0o600))
	assert.Equal(t, "sub scheduler", getLogDownload(t, server, subPath+"/log/download", filePrefix+"-scheduler.log"))

	code, headers, body := postLogForm(t, server,
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/log/download", dagName, startBody.DagRunId, subDAGRunID), "")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, disposition, headers.Get("Content-Disposition"))
	require.Equal(t, logs, readLogArchive(t, body))

	root := server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/log/download", dagName, startBody.DagRunId)).
		ExpectStatus(http.StatusOK).Send(t)
	for name := range readLogArchive(t, root.Body) {
		assert.True(t, strings.HasPrefix(name, "001-call_child/"))
	}

	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/log/download",
			dagName, startBody.DagRunId, "non_existent_sub_run"),
	).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestGetDAGRunSpecInline(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	inlineSpec := `steps:
  - name: inline_step
    run: "echo inline_dag_test"`

	name := "inline_spec_dag"

	// Execute an inline DAG run
	execResp := server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec: inlineSpec,
		Name: &name,
	}).ExpectStatus(http.StatusOK).Send(t)

	var execBody api.ExecuteDAGRunFromSpec200JSONResponse
	execResp.Unmarshal(t, &execBody)
	require.NotEmpty(t, execBody.DagRunId)

	specBody := requireDAGRunSpec(t, server, name, execBody.DagRunId)
	require.Contains(t, specBody.Spec, "echo inline_dag_test")
}

// A start from a spec whose params are refused answers 400 with the refusal,
// as a start of a stored DAG does, not 500.
func TestExecuteDAGRunFromSpecRejectsRefusedParams(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	for _, tt := range []struct {
		name    string
		spec    string
		params  string
		message string
	}{
		{
			name: "TooManyPositional",
			spec: `params: "p1 p2"
steps:
  - name: echo
    run: echo "${1} ${2}"`,
			params:  "one two three",
			message: "too many positional params: expected at most 2, got 3",
		},
		{
			name: "TypedParamCoercion",
			spec: `params:
  - name: count
    type: integer
    required: true
steps:
  - name: echo
    run: echo "${count}"`,
			params:  "count=abc",
			message: `cannot coerce "abc" to integer`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := "inline_refused_params_" + strings.ToLower(tt.name)
			resp := server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
				Spec:   tt.spec,
				Name:   &name,
				Params: &tt.params,
			}).ExpectStatus(http.StatusBadRequest).Send(t)

			var errResp api.Error
			resp.Unmarshal(t, &errResp)
			require.Equal(t, api.ErrorCodeBadRequest, errResp.Code)
			require.Contains(t, errResp.Message, tt.message)
		})
	}
}

func TestGetDAGRunSpecInlineStartWithLabelsDoesNotPatchSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	inlineSpec := `steps:
  - name: inline_step
    run: "echo inline_start_labels"`
	name := "inline_spec_start_labels"
	labels := []string{"env=prod", "team=backend"}

	execResp := server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec:   inlineSpec,
		Name:   &name,
		Labels: &labels,
	}).ExpectStatus(http.StatusOK).Send(t)

	var execBody api.ExecuteDAGRunFromSpec200JSONResponse
	execResp.Unmarshal(t, &execBody)
	require.NotEmpty(t, execBody.DagRunId)

	details := requireDAGRunDetails(t, server, name, execBody.DagRunId)
	require.NotNil(t, details.DagRunDetails.Labels)
	assert.ElementsMatch(t, labels, *details.DagRunDetails.Labels)

	specBody := requireDAGRunSpec(t, server, name, execBody.DagRunId)
	require.Contains(t, specBody.Spec, "echo inline_start_labels")
	require.NotContains(t, specBody.Spec, "labels:")
	require.NotContains(t, specBody.Spec, "tags:")
	require.NotContains(t, specBody.Spec, "env=prod")
	require.NotContains(t, specBody.Spec, "team=backend")
}

func requireDAGRunSpec(t *testing.T, server test.Server, dagName, dagRunID string) api.GetDAGRunSpec200JSONResponse {
	t.Helper()

	var specBody api.GetDAGRunSpec200JSONResponse
	require.Eventually(t, func() bool {
		specResp := server.Client().Get(
			fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", dagName, dagRunID),
		).Send(t)
		if specResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		specResp.Unmarshal(t, &specBody)
		return specBody.Spec != ""
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	return specBody
}

func requireDAGRunDetails(t *testing.T, server test.Server, dagName, dagRunID string) api.GetDAGRunDetails200JSONResponse {
	t.Helper()

	var details api.GetDAGRunDetails200JSONResponse
	require.Eventually(t, func() bool {
		resp := server.Client().Get(
			fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, dagRunID),
		).Send(t)
		if resp.Response.StatusCode() != http.StatusOK {
			return false
		}

		resp.Unmarshal(t, &details)
		return details.DagRunDetails.DagRunId == dagRunID
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	return details
}

func TestGetDAGRunSpecInlineEnqueueWithLabelsPatchesSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	inlineSpec := `steps:
  - name: inline_step
    run: "echo inline_enqueue_labels"`
	name := "inline_enqueue_labels"
	labels := []string{"env=prod", "team=backend"}

	enqResp := server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
		Spec:   inlineSpec,
		Name:   &name,
		Labels: &labels,
	}).ExpectStatus(http.StatusOK).Send(t)

	var enqBody api.EnqueueDAGRunFromSpec200JSONResponse
	enqResp.Unmarshal(t, &enqBody)
	require.NotEmpty(t, enqBody.DagRunId)

	require.Eventually(t, func() bool {
		statusResp := server.Client().
			Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", name, enqBody.DagRunId)).
			Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		status := dagRunStatus.DagRunDetails.Status
		return status == api.Status(ir.Queued) ||
			status == api.Status(ir.Running) ||
			status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)
	details := requireDAGRunDetails(t, server, name, enqBody.DagRunId)
	require.NotNil(t, details.DagRunDetails.Labels)
	assert.ElementsMatch(t, labels, *details.DagRunDetails.Labels)

	specResp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", name, enqBody.DagRunId),
	).ExpectStatus(http.StatusOK).Send(t)

	var specBody api.GetDAGRunSpec200JSONResponse
	specResp.Unmarshal(t, &specBody)
	require.Contains(t, specBody.Spec, "echo inline_enqueue_labels")
	require.Contains(t, specBody.Spec, "labels:")
	require.NotContains(t, specBody.Spec, "tags:")
	require.Contains(t, specBody.Spec, "env=prod")
	require.Contains(t, specBody.Spec, "team=backend")
}

func TestOperatorCannotSubmitInlineDAGSpec(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	operatorKey := createAPIKeyForRole(t, server, adminToken, "operator-inline-spec", api.UserRoleOperator)

	storedDAGSpec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
	storedDAGName := "operator_existing_dag"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: storedDAGName,
		Spec: &storedDAGSpec,
	}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+storedDAGName+"/start", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(operatorKey).
		ExpectStatus(http.StatusOK).
		Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	inlineDAGSpec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("echo inline denied"))
	inlineDAGName := "operator_inline_spec_denied"
	executeResp := server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec: inlineDAGSpec,
		Name: &inlineDAGName,
	}).
		WithBearerToken(operatorKey).
		Send(t)
	require.Equal(t, http.StatusForbidden, executeResp.Response.StatusCode())

	inlineEnqueueDAGName := "operator_inline_enqueue_denied"
	enqueueResp := server.Client().Post("/api/v1/dag-runs/enqueue", api.EnqueueDAGRunFromSpecJSONRequestBody{
		Spec: inlineDAGSpec,
		Name: &inlineEnqueueDAGName,
	}).
		WithBearerToken(operatorKey).
		Send(t)
	require.Equal(t, http.StatusForbidden, enqueueResp.Response.StatusCode())

	invalidInlineSpec := ":"
	invalidInlineDAGName := "operator_invalid_inline_spec_denied"
	invalidResp := server.Client().Post("/api/v1/dag-runs", api.ExecuteDAGRunFromSpecJSONRequestBody{
		Spec: invalidInlineSpec,
		Name: &invalidInlineDAGName,
	}).
		WithBearerToken(operatorKey).
		Send(t)
	require.Equal(t, http.StatusForbidden, invalidResp.Response.StatusCode())
}

func TestOperatorCannotSubmitEditedRetrySpec(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	operatorKey := createAPIKeyForRole(t, server, adminToken, "operator-edit-retry", api.UserRoleOperator)

	dagSpec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
	dagName := "operator_edit_retry_source"
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusOK).
		Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)
	waitForDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded || status.Status == ir.Failed
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", dagName, startBody.DagRunId),
		api.RetryDAGRunJSONRequestBody{},
	).
		WithBearerToken(operatorKey).
		ExpectStatus(http.StatusOK).
		Send(t)
	waitForDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded || status.Status == ir.Failed
	})

	editedSpec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("echo edited retry denied"))
	previewResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/edit-retry/preview", dagName, startBody.DagRunId),
		api.PreviewEditRetryDAGRunJSONRequestBody{
			Spec: editedSpec,
		},
	).
		WithBearerToken(operatorKey).
		Send(t)
	require.Equal(t, http.StatusForbidden, previewResp.Response.StatusCode())

	editRetryRunID := "operator-edit-retry-denied"
	editResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/edit-retry", dagName, startBody.DagRunId),
		api.EditRetryDAGRunJSONRequestBody{
			DagRunId: &editRetryRunID,
			Spec:     editedSpec,
		},
	).
		WithBearerToken(operatorKey).
		Send(t)
	require.Equal(t, http.StatusForbidden, editResp.Response.StatusCode())
}

func TestGetDAGRunSpecFileEnqueueWithLabelsDoesNotPatchSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := `steps:
  - name: main
    run: "echo file_enqueue_labels"`
	dagName := "file_enqueue_labels"
	labels := []string{"env=staging", "priority=low"}

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	enqResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/enqueue", dagName),
		api.EnqueueDAGDAGRunJSONRequestBody{Labels: &labels},
	).ExpectStatus(http.StatusOK).Send(t)

	var enqBody api.EnqueueDAGDAGRun200JSONResponse
	enqResp.Unmarshal(t, &enqBody)
	require.NotEmpty(t, enqBody.DagRunId)

	require.Eventually(t, func() bool {
		statusResp := server.Client().
			Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, enqBody.DagRunId)).
			Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		status := dagRunStatus.DagRunDetails.Status
		return status == api.Status(ir.Queued) ||
			status == api.Status(ir.Running) ||
			status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)
	details := requireDAGRunDetails(t, server, dagName, enqBody.DagRunId)
	require.NotNil(t, details.DagRunDetails.Labels)
	assert.ElementsMatch(t, labels, *details.DagRunDetails.Labels)

	specResp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/spec", dagName, enqBody.DagRunId),
	).ExpectStatus(http.StatusOK).Send(t)

	var specBody api.GetDAGRunSpec200JSONResponse
	specResp.Unmarshal(t, &specBody)
	require.Contains(t, specBody.Spec, "echo file_enqueue_labels")
	require.NotContains(t, specBody.Spec, "labels:")
	require.NotContains(t, specBody.Spec, "tags:")
	require.NotContains(t, specBody.Spec, "env=staging")
	require.NotContains(t, specBody.Spec, "priority=low")
}

func TestGetSubDAGRunSpec(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	childCommand := test.Output("subdag-spec")

	// Create a parent DAG with an inline sub-DAG definition
	dagSpec := fmt.Sprintf(`steps:
  - name: call_child
    action: dag.run
    with:
      dag: child_dag
      params: "MSG=hello"

---

name: child_dag
params:
  - MSG
steps:
  - name: echo_message
    run: %q`, childCommand)

	// Create the parent DAG
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "parent_dag_for_subdag_spec",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Start the parent DAG
	startResp := server.Client().Post("/api/v1/dags/parent_dag_for_subdag_spec/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	status := waitForDAGRunStatus(t, server, "parent_dag_for_subdag_spec", startBody.DagRunId, 30*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				len(status.Nodes) == 1 &&
				len(status.Nodes[0].SubRuns) == 1
		},
	)
	require.Len(t, status.Nodes, 1, "Expected 1 node (the call_child step)")

	callNode := status.Nodes[0]
	require.Equal(t, "call_child", callNode.Step.Name)
	subDAGRunID := callNode.SubRuns[0].DAGRunID

	// Test 1: Fetch the sub-DAG spec successfully
	subSpecResp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/parent_dag_for_subdag_spec/%s/sub-dag-runs/%s/spec",
			startBody.DagRunId, subDAGRunID),
	).ExpectStatus(http.StatusOK).Send(t)

	var subSpecBody api.GetSubDAGRunSpec200JSONResponse
	subSpecResp.Unmarshal(t, &subSpecBody)
	require.NotEmpty(t, subSpecBody.Spec, "Sub-DAG spec should not be empty")
	require.Contains(t, subSpecBody.Spec, "child_dag", "Spec should contain child_dag name")
	require.Contains(t, subSpecBody.Spec, "echo_message", "Spec should contain echo_message step")
	require.Contains(t, subSpecBody.Spec, "subdag-spec", "Spec should contain the command")

	// Test 2: 404 for non-existent sub-DAG run ID
	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/parent_dag_for_subdag_spec/%s/sub-dag-runs/%s/spec",
			startBody.DagRunId, "non_existent_sub_dag_id"),
	).ExpectStatus(http.StatusNotFound).Send(t)

	// Test 3: 404 for non-existent parent DAG
	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/non_existent_dag/%s/sub-dag-runs/%s/spec",
			startBody.DagRunId, subDAGRunID),
	).ExpectStatus(http.StatusNotFound).Send(t)

	// Test 4: 404 for non-existent parent DAG run ID
	_ = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/parent_dag_for_subdag_spec/%s/sub-dag-runs/%s/spec",
			"non_existent_run_id", subDAGRunID),
	).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestResumeSavedApproval(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = false
	}))
	dag := server.DAG(t, `name: saved-approval
steps:
  - name: gate
    run: echo approved
    approval:
      prompt: Approve
  - name: after
    depends: gate
    run: echo resumed
`)
	ref := seedLatestDAGRunStatus(t, server, dag.DAG, "run-1", ir.Waiting, seedDAGRunStatusOptions{
		nodeStatuses: map[string]ir.NodeStatus{"gate": ir.NodeSucceeded},
	})
	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	status.Nodes[0].ApprovedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))
	status.Nodes[0].ApprovedBy = "reviewer"
	status.Log = filepath.Join(t.TempDir(), "run.log")
	require.NoError(t, attempt.Open(server.Context))
	require.NoError(t, attempt.Write(server.Context, *status))
	require.NoError(t, attempt.Close(server.Context))
	details := requireDAGRunDetails(t, server, ref.Name, ref.ID)
	require.Equal(t, new(true), details.DagRunDetails.ApprovalResumePending)
	path := fmt.Sprintf("/api/v1/dag-runs/%s/%s/resume?remoteNode=local", ref.Name, ref.ID)
	response := server.Client().Post(path, nil).ExpectStatus(http.StatusOK).Send(t)
	var resumed api.ResumeDAGRun200JSONResponse
	response.Unmarshal(t, &resumed)
	require.True(t, resumed.Resumed)
	latest := waitForStoredDAGRunStatus(t, server, ref.Name, ref.ID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
	require.Equal(t, status.Nodes[0].ApprovedAt, latest.Nodes[0].ApprovedAt)
	require.Equal(t, "reviewer", latest.Nodes[0].ApprovedBy)
}

func TestApproveDAGRunStep(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = false
	}))

	dagSpec := fmt.Sprintf(`type: graph
steps:
  - name: wait-step
    run: %q
    approval:
      prompt: "Please approve"
  - name: after-wait
    depends: [wait-step]
    run: "echo approved"`, "exit 0")

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "approval_test_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Start the DAG
	startResp := server.Client().Post("/api/v1/dags/approval_test_dag/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	// Wait for DAG to enter Wait status
	waitForStoredDAGRunStatus(t, server, "approval_test_dag", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "wait-step", ir.NodeWaiting)
	})

	// Approve the wait step
	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/approval_test_dag/%s/steps/wait-step/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)

	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.Equal(t, startBody.DagRunId, approveBody.DagRunId)
	require.Equal(t, "wait-step", approveBody.StepName)
	require.True(t, approveBody.Resumed)

	// A standalone server resumes directly, even with queues disabled.
	waitForStoredDAGRunStatus(t, server, "approval_test_dag", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

// Approving one waiting step resumes the branches it unblocks even while a
// step on an independent branch still waits for approval.
func TestApproveDAGRunStepResumesIndependentBranch(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := `type: graph
steps:
  - id: gate_a
    run: "exit 0"
    approval:
      prompt: "Approve A"
  - id: gate_b
    run: "exit 0"
    approval:
      prompt: "Approve B"
  - id: after_a
    depends: [gate_a]
    run: "exit 0"
  - id: after_b
    depends: [gate_b]
    run: "exit 0"`

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "approval_independent_branches",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/approval_independent_branches/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waitForStoredDAGRunStatus(t, server, "approval_independent_branches", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "gate_a", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "gate_b", ir.NodeWaiting)
	})

	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/approval_independent_branches/%s/steps/gate_a/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)
	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.True(t, approveBody.Resumed)

	// The unblocked branch runs to completion while gate_b still waits.
	waitForStoredDAGRunStatus(t, server, "approval_independent_branches", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "after_a", ir.NodeSucceeded) &&
			hasNodeWithStatus(status, "gate_b", ir.NodeWaiting)
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/approval_independent_branches/%s/steps/gate_b/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)

	waitForStoredDAGRunStatus(t, server, "approval_independent_branches", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestCompleteHumanTask(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := `steps:
  - id: review
    action: human.task
    with:
      prompt: "Choose the replica count"
      form:
        type: object
        properties:
          count:
            type: integer
            minimum: 1
        required: [count]
  - id: deploy
    depends: review
    run: test "${steps.review.outputs.count}" = "3"`

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "human_task_api_test",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/human_task_api_test/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waitForStoredDAGRunStatus(t, server, "human_task_api_test", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "review", ir.NodeWaiting)
	})

	detailsResp := server.Client().Get(fmt.Sprintf(
		"/api/v1/dag-runs/human_task_api_test/%s", startBody.DagRunId,
	)).ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGRunDetails200JSONResponse
	detailsResp.Unmarshal(t, &details)
	require.Len(t, details.DagRunDetails.Nodes, 2)
	require.NotNil(t, details.DagRunDetails.Nodes[0].Step.HumanTask)
	require.Equal(t, "Choose the replica count", details.DagRunDetails.Nodes[0].Step.HumanTask.Prompt)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s/steps/review/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s/human-tasks/review/complete", startBody.DagRunId),
		map[string]any{"count": "not-a-number"},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	completeResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s/human-tasks/review/complete", startBody.DagRunId),
		map[string]any{"count": 3},
	).ExpectStatus(http.StatusOK).Send(t)
	var completeBody api.CompleteHumanTask200JSONResponse
	completeResp.Unmarshal(t, &completeBody)
	require.Equal(t, "review", completeBody.StepId)
	require.True(t, completeBody.Queued)
	require.True(t, completeBody.ResumeRequested)
	require.Zero(t, completeBody.RemainingWaitingSteps)

	queuedStatus := waitForStoredDAGRunStatus(t, server, "human_task_api_test", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Queued && hasNodeWithStatus(status, "review", ir.NodeSucceeded)
	})
	queueName := queuedStatus.ProcGroup
	if queueName == "" {
		queueName = queuedStatus.Name
	}
	queuedItems, err := server.QueueStore.ListByDAGName(t.Context(), queueName, queuedStatus.Name)
	require.NoError(t, err)
	require.Len(t, queuedItems, 1)
	queuedRef, err := queuedItems[0].Data()
	require.NoError(t, err)
	require.Equal(t, queuedStatus.DAGRun(), *queuedRef)

	idempotentResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s/human-tasks/review/complete", startBody.DagRunId),
		map[string]any{"count": 3},
	).ExpectStatus(http.StatusOK).Send(t)
	idempotentResp.Unmarshal(t, &completeBody)
	require.True(t, completeBody.AlreadyCompleted)
	require.False(t, completeBody.Queued)
	require.False(t, completeBody.ResumeRequested)

	// While the item is queued and indexed, API details must not report a pending resume.
	queuedDetailsResp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s", startBody.DagRunId),
	).ExpectStatus(http.StatusOK).Send(t)
	var queuedDetailsBody api.GetDAGRunDetails200JSONResponse
	queuedDetailsResp.Unmarshal(t, &queuedDetailsBody)
	require.Nil(t, queuedDetailsBody.DagRunDetails.HumanTaskResumePending)

	// Removing the queue item leaves the unacknowledged queued admission pending recovery.
	_, err = server.QueueStore.DequeueByDAGRunID(t.Context(), queueName, queuedStatus.DAGRun())
	require.NoError(t, err)
	queuedDetailsResp = server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/human_task_api_test/%s", startBody.DagRunId),
	).ExpectStatus(http.StatusOK).Send(t)
	queuedDetailsResp.Unmarshal(t, &queuedDetailsBody)
	require.Equal(t, new(true), queuedDetailsBody.DagRunDetails.HumanTaskResumePending)
}

// A push-back through the API validates feedback, honors the expected
// iteration, resets the rewind target with the feedback, and queues the run.
const humanTaskPushBackSpec = `steps:
  - id: implement
    run: echo "implement ${feedback}"
  - id: review
    depends: implement
    action: human.task
    with:
      prompt: "Review the change"
      push_back:
        rewind_to: implement
        form:
          type: object
          properties:
            feedback:
              type: string
          required: [feedback]
  - id: publish
    depends: review
    run: echo publish`

func TestPushBackHumanTask(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := humanTaskPushBackSpec
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "human_task_push_back_api_test",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/human_task_push_back_api_test/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waitForStoredDAGRunStatus(t, server, "human_task_push_back_api_test", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "review", ir.NodeWaiting)
	})

	detailsResp := server.Client().Get(fmt.Sprintf(
		"/api/v1/dag-runs/human_task_push_back_api_test/%s", startBody.DagRunId,
	)).ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGRunDetails200JSONResponse
	detailsResp.Unmarshal(t, &details)
	require.Len(t, details.DagRunDetails.Nodes, 3)
	review := details.DagRunDetails.Nodes[1]
	require.Equal(t, "review", review.Step.Name)
	require.NotNil(t, review.Step.HumanTask)
	require.NotNil(t, review.Step.HumanTask.PushBack)
	require.Equal(t, "implement", review.Step.HumanTask.PushBack.RewindTo)
	require.NotNil(t, review.Step.HumanTask.PushBack.Form)
	require.Equal(t, []any{"feedback"}, (*review.Step.HumanTask.PushBack.Form)["required"])

	pushBackPath := fmt.Sprintf("/api/v1/dag-runs/human_task_push_back_api_test/%s/human-tasks/review/push-back", startBody.DagRunId)
	server.Client().Post(pushBackPath, map[string]any{}).ExpectStatus(http.StatusBadRequest).Send(t)
	server.Client().Post(pushBackPath+"?expectedIteration=1", map[string]any{"feedback": "add tests"}).
		ExpectStatus(http.StatusConflict).Send(t)

	pushBackResp := server.Client().Post(pushBackPath+"?expectedIteration=0", map[string]any{"feedback": "add tests"}).
		ExpectStatus(http.StatusOK).Send(t)
	var pushBackBody api.PushBackHumanTask200JSONResponse
	pushBackResp.Unmarshal(t, &pushBackBody)
	require.Equal(t, "review", pushBackBody.StepId)
	require.Equal(t, "implement", pushBackBody.RewindTo)
	require.Equal(t, 1, pushBackBody.Iteration)
	require.True(t, pushBackBody.ResumeRequested)
	require.True(t, pushBackBody.Queued)

	queued := waitForStoredDAGRunStatus(t, server, "human_task_push_back_api_test", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Queued && hasNodeWithStatus(status, "implement", ir.NodeNotStarted)
	})
	implement := requireNodeByName(t, queued, "implement")
	require.Equal(t, 1, implement.ApprovalIteration)
	require.Equal(t, map[string]string{"feedback": "add tests"}, implement.PushBackInputs)

	server.Client().Post(pushBackPath, map[string]any{"feedback": "again"}).ExpectStatus(http.StatusConflict).Send(t)
}

// A push-back resume of a run owned by a remote worker stays queued when the
// run is read before any worker claims the resumed attempt.
func TestPushBackRemoteResumeStaysQueued(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	const dagName = "human_task_push_back_remote_test"
	dagSpec := humanTaskPushBackSpec
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waiting := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && status.FinishedAt != "" && hasNodeWithStatus(status, "review", ir.NodeWaiting) &&
			hasRunProcessIdentity(status)
	})
	// The run actually waited in a local process, which compacts its status
	// file on exit and would replace the writes below with its last status.
	// A remote worker leaves no such process, so wait until the process
	// itself is gone; a stale heartbeat alone does not prove that.
	require.Eventually(t, func() bool {
		matched, _, ok := procutil.MatchesStartTime(int(waiting.PID), waiting.PIDStartedAt)
		return !ok || !matched
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	// The wait was reported by a remote worker that stays alive but idle.
	const workerID = "worker-1"
	_, swapped, err := server.DAGRunRepository.CompareAndSwapLatestAttemptStatus(
		server.Context,
		waiting.DAGRun(),
		waiting.AttemptID,
		ir.Waiting,
		func(latest *ir.DAGRunStatus) error {
			latest.WorkerID = workerID
			return nil
		},
		persis.DAGRunCompareAndSwapOptions{},
	)
	require.NoError(t, err)
	require.True(t, swapped)
	require.NoError(t, server.WorkerHeartbeatStore.Upsert(server.Context, dispatch.WorkerHeartbeatRecord{
		WorkerID:        workerID,
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		Stats:           &dispatch.WorkerStats{RunningTasks: []*dispatch.RunningTask{}},
	}))

	pushBackPath := fmt.Sprintf("/api/v1/dag-runs/%s/%s/human-tasks/review/push-back", dagName, startBody.DagRunId)
	pushBackResp := server.Client().Post(pushBackPath, map[string]any{"feedback": "add tests"}).
		ExpectStatus(http.StatusOK).Send(t)
	var pushBackBody api.PushBackHumanTask200JSONResponse
	pushBackResp.Unmarshal(t, &pushBackBody)
	require.True(t, pushBackBody.Queued)

	detailsResp := server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, startBody.DagRunId)).
		ExpectStatus(http.StatusOK).Send(t)
	var details api.GetDAGRunDetails200JSONResponse
	detailsResp.Unmarshal(t, &details)
	require.Equal(t, api.Status(ir.Queued), details.DagRunDetails.Status)

	stored := test.ReadRunStatus(server.Context, t, server.DAGRunRepository, waiting.DAGRun())
	require.Equal(t, ir.Queued, stored.Status)
}

// Approving the last dependency of a step that waits on a completed human task
// queues the human-task resume, even while another task keeps waiting.
func TestApproveQueuesUnblockedHumanTaskJoin(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: "human_task_approval_join", MaxActiveRuns: 1}}}
	}))

	dagSpec := `type: graph
steps:
  - id: review
    action: human.task
    with:
      prompt: "Review"
  - id: gate
    run: "exit 0"
    approval:
      prompt: "Approve"
  - id: other
    action: human.task
    with:
      prompt: "Other"
  - id: join
    depends: [review, gate]
    run: "exit 0"`

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "human_task_approval_join",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/human_task_approval_join/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waitForStoredDAGRunStatus(t, server, "human_task_approval_join", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "review", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "gate", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "other", ir.NodeWaiting)
	})

	completeResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_approval_join/%s/human-tasks/review/complete", startBody.DagRunId),
		map[string]any{},
	).ExpectStatus(http.StatusOK).Send(t)
	var completeBody api.CompleteHumanTask200JSONResponse
	completeResp.Unmarshal(t, &completeBody)
	require.False(t, completeBody.ResumeRequested)

	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_approval_join/%s/steps/gate/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)
	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.True(t, approveBody.Resumed)

	waitForStoredDAGRunStatus(t, server, "human_task_approval_join", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Queued && hasNodeWithStatus(status, "other", ir.NodeWaiting)
	})
	startResumeQueue(t, server)
	waitForStoredDAGRunStatus(t, server, "human_task_approval_join", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "join", ir.NodeSucceeded) &&
			hasNodeWithStatus(status, "other", ir.NodeWaiting)
	})
}

// A push-back cannot resume while a failed step would re-run and another step
// waits, so it stays stored. Approving the last waiting step must then queue
// the resume like a human-task checkpoint instead of starting dagu retry.
func TestApproveQueuesPendingHumanTaskPushBack(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: "human_task_push_back_approval", MaxActiveRuns: 1}}}
	}))

	dagSpec := `type: graph
steps:
  - id: lint
    run: "exit 1"
    continue_on:
      failure: true
  - id: gate
    run: "exit 0"
    approval:
      prompt: "Approve"
  - id: implement
    run: "exit 0"
  - id: review
    depends: implement
    action: human.task
    with:
      prompt: "Review"
      push_back:
        rewind_to: implement`

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "human_task_push_back_approval",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/human_task_push_back_approval/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)

	waitForStoredDAGRunStatus(t, server, "human_task_push_back_approval", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "lint", ir.NodeFailed) &&
			hasNodeWithStatus(status, "gate", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "review", ir.NodeWaiting)
	})

	pushBackResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_push_back_approval/%s/human-tasks/review/push-back", startBody.DagRunId),
		map[string]any{},
	).ExpectStatus(http.StatusOK).Send(t)
	var pushBackBody api.PushBackHumanTask200JSONResponse
	pushBackResp.Unmarshal(t, &pushBackBody)
	require.False(t, pushBackBody.ResumeRequested)

	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/human_task_push_back_approval/%s/steps/gate/approve", startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)
	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.True(t, approveBody.Resumed)

	queued := waitForStoredDAGRunStatus(t, server, "human_task_push_back_approval", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Queued
	})
	implement := requireNodeByName(t, queued, "implement")
	require.Equal(t, ir.NodeNotStarted, implement.Status)
	require.Equal(t, 1, implement.ApprovalIteration)
}

func TestManualStepActionsRejectWhileDAGRunIsRunning(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	startResumeQueue(t, server)
	release := newHoldFile(t)

	dagName := "approval_running_dag"
	dagSpec := fmt.Sprintf(`type: graph
steps:
  - name: wait-step
    run: "exit 0"
    approval:
      prompt: "Please approve"
  - name: long-step
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Running &&
			hasNodeWithStatus(status, "wait-step", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "long-step", ir.NodeRunning)
	})

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/approve", dagName, startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var body api.ApproveDAGRunStep400JSONResponse
	resp.Unmarshal(t, &body)
	require.Contains(t, body.Message, "dag-run is not waiting for approval")

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/reject", dagName, startBody.DagRunId),
		api.RejectStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/push-back", dagName, startBody.DagRunId),
		api.PushBackStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	runningStatus := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Running &&
			hasNodeWithStatus(status, "wait-step", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "long-step", ir.NodeRunning)
	})
	waitStep := requireNodeByName(t, runningStatus, "wait-step")
	require.Empty(t, waitStep.ApprovedAt)
	require.Empty(t, waitStep.ApprovedBy)
	require.Empty(t, waitStep.RejectedBy)
	require.Empty(t, waitStep.RejectionReason)
	require.Zero(t, waitStep.ApprovalIteration)
	require.Empty(t, waitStep.PushBackHistory)

	releaseHoldFile(t, release)
	waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "wait-step", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "long-step", ir.NodeSucceeded)
	})

	server.Client().Patch(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/status", dagName, startBody.DagRunId),
		api.UpdateDAGRunStepStatusJSONRequestBody{Status: api.NodeStatusSuccess},
	).ExpectStatus(http.StatusBadRequest).Send(t)
	waitingStatus := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "wait-step", ir.NodeWaiting)
	})
	require.Equal(t, ir.NodeWaiting, requireNodeByName(t, waitingStatus, "wait-step").Status)

	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/approve", dagName, startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)

	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.True(t, approveBody.Resumed)

	waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestManualSubDAGStepActionsRejectWhileRootDAGRunIsRunning(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	release := newHoldFile(t)

	dagName := "approval_subdag_root_running"
	dagSpec := fmt.Sprintf(`type: graph
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child_dag
  - name: parent-long
    run: |
%s

---
name: child_dag
type: graph
steps:
  - name: child-wait
    run: "exit 0"
    approval:
      prompt: "Approve child"
  - name: other-wait
    run: "exit 0"
    approval:
      prompt: "Approve other branch"
  - name: after-child
    depends: [child-wait]
    run: "exit 0"`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	var subDAGRunID string
	rootStatus := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		callChild := findNodeByName(status, "call-child")
		if callChild == nil || len(callChild.SubRuns) != 1 {
			return false
		}
		subDAGRunID = callChild.SubRuns[0].DAGRunID
		return status.Status == ir.Running &&
			callChild.Status == ir.NodeWaiting &&
			hasNodeWithStatus(status, "parent-long", ir.NodeRunning) &&
			subDAGRunID != ""
	})
	rootRef := ir.NewDAGRunRef(dagName, startBody.DagRunId)

	waitForStoredSubDAGRunStatus(t, server, rootRef, subDAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "child-wait", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "other-wait", ir.NodeWaiting)
	})

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/child-wait/approve", dagName, startBody.DagRunId, subDAGRunID),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var body api.ApproveSubDAGRunStep400JSONResponse
	resp.Unmarshal(t, &body)
	require.Contains(t, body.Message, "root dag-run is not waiting for approval")

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/child-wait/reject", dagName, startBody.DagRunId, subDAGRunID),
		api.RejectStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/child-wait/push-back", dagName, startBody.DagRunId, subDAGRunID),
		api.PushBackStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)

	childStatus := waitForStoredSubDAGRunStatus(t, server, rootRef, subDAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "child-wait", ir.NodeWaiting)
	})
	childWait := requireNodeByName(t, childStatus, "child-wait")
	require.Empty(t, childWait.ApprovedAt)
	require.Empty(t, childWait.ApprovedBy)
	require.Empty(t, childWait.RejectedBy)
	require.Empty(t, childWait.RejectionReason)
	require.Zero(t, childWait.ApprovalIteration)
	require.Empty(t, childWait.PushBackHistory)

	releaseHoldFile(t, release)
	waitForStoredDAGRunStatus(t, server, dagName, rootStatus.DAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "call-child", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "parent-long", ir.NodeSucceeded)
	})

	updateResp := server.Client().Patch(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/child-wait/status", dagName, startBody.DagRunId, subDAGRunID),
		api.UpdateSubDAGRunStepStatusJSONRequestBody{Status: api.NodeStatusSuccess},
	).ExpectStatus(http.StatusBadRequest).Send(t)
	var updateBody api.UpdateSubDAGRunStepStatus400JSONResponse
	updateResp.Unmarshal(t, &updateBody)
	require.Contains(t, updateBody.Message, subDAGRunID)
	waitingChildStatus := waitForStoredSubDAGRunStatus(t, server, rootRef, subDAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "child-wait", ir.NodeWaiting)
	})
	require.Equal(t, ir.NodeWaiting, requireNodeByName(t, waitingChildStatus, "child-wait").Status)

	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/child-wait/approve", dagName, startBody.DagRunId, subDAGRunID),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)

	var approveBody api.ApproveSubDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.False(t, approveBody.Resumed)

	// Child approvals remain waiting until every manual gate is resolved.
	waitForStoredSubDAGRunStatus(t, server, rootRef, subDAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "child-wait", ir.NodeSucceeded) &&
			hasNodeWithStatus(status, "other-wait", ir.NodeWaiting) && hasNodeWithStatus(status, "after-child", ir.NodeNotStarted)
	})
	approveResp = server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/other-wait/approve", dagName, startBody.DagRunId, subDAGRunID),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)
	approveResp.Unmarshal(t, &approveBody)
	require.True(t, approveBody.Resumed)

	waitForStoredSubDAGRunStatus(t, server, rootRef, subDAGRunID, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestApproveDAGRunStepResumeRefreshesProcessIdentity(t *testing.T) {
	t.Parallel()
	const (
		procHeartbeatInterval = 150 * time.Millisecond
		procStaleThreshold    = 2 * time.Second
	)

	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Proc.HeartbeatInterval = procHeartbeatInterval
		cfg.Proc.StaleThreshold = procStaleThreshold
	}))
	startResumeQueue(t, server)
	release := newHoldFile(t)

	dagName := "approval_long_resume_dag"
	dagSpec := fmt.Sprintf(`type: graph
steps:
  - name: wait-step
    run: "exit 0"
    approval:
      prompt: "Please approve"
  - name: after-wait
    depends: [wait-step]
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	waitingStatus := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "wait-step", ir.NodeWaiting) &&
			hasRunProcessIdentity(status)
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/approve", dagName, startBody.DagRunId),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusOK).Send(t)

	runningStatus := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Running &&
			hasNodeWithStatus(status, "after-wait", ir.NodeRunning) &&
			status.AttemptID != "" &&
			status.AttemptID != waitingStatus.AttemptID &&
			hasRunProcessIdentity(status)
	})
	require.NotEqual(t, waitingStatus.PID, runningStatus.PID)
	require.NotEqual(t, waitingStatus.PIDStartedAt, runningStatus.PIDStartedAt)
	require.Eventually(t, func() bool {
		alive, err := server.ProcRepository.IsAttemptAlive(server.Context, dagName, runningStatus.DAGRun(), runningStatus.AttemptID)
		return err == nil && alive
	}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)

	// Past the stale threshold, only heartbeats keep the new attempt's proc
	// entry, written before the check above, fresh.
	time.Sleep(procStaleThreshold)

	resp := server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, startBody.DagRunId)).
		ExpectStatus(http.StatusOK).
		Send(t)
	var details api.GetDAGRunDetails200JSONResponse
	resp.Unmarshal(t, &details)
	require.Equal(t, api.Status(ir.Running), details.DagRunDetails.Status)

	releaseHoldFile(t, release)
	waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestApproveDAGRunStepWithInputs(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := fmt.Sprintf(`type: graph
steps:
  - name: wait-step
    run: %q
    approval:
      prompt: "Please provide reason"
      input:
        - reason
        - approver
      required:
        - reason
  - name: hold-step
    run: %q
    approval:
      prompt: "Keep the DAG waiting"`, "exit 0", "exit 0")

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "approval_inputs_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Start the DAG
	startResp := server.Client().Post("/api/v1/dags/approval_inputs_dag/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	// Wait for DAG to enter Wait status
	waitForStoredDAGRunStatus(t, server, "approval_inputs_dag", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "wait-step", ir.NodeWaiting) &&
			hasNodeWithStatus(status, "hold-step", ir.NodeWaiting)
	})

	// Approve with inputs
	inputs := map[string]string{
		"reason":   "testing",
		"approver": "test-user",
	}
	approveResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/approval_inputs_dag/%s/steps/wait-step/approve", startBody.DagRunId),
		api.ApproveStepRequest{Inputs: &inputs},
	).ExpectStatus(http.StatusOK).Send(t)

	var approveBody api.ApproveDAGRunStep200JSONResponse
	approveResp.Unmarshal(t, &approveBody)
	require.False(t, approveBody.Resumed)

	// The second waiting step keeps the DAG in a non-terminal state while the
	// approved node's API-side mutation is persisted.
	status := waitForStoredDAGRunStatus(t, server, "approval_inputs_dag", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting &&
			hasNodeWithStatus(status, "wait-step", ir.NodeSucceeded) &&
			hasNodeWithStatus(status, "hold-step", ir.NodeWaiting)
	})
	require.Len(t, status.Nodes, 2)

	var waitNode *ir.Node
	for _, node := range status.Nodes {
		if node.Step.Name == "wait-step" {
			waitNode = node
		}
	}
	require.NotNil(t, waitNode)
	require.Equal(t, inputs, waitNode.ApprovalInputs)

	require.NotNil(t, waitNode.OutputVariables)
	reasonRaw, ok := waitNode.OutputVariables.Load("reason")
	require.True(t, ok)
	require.Equal(t, "reason=testing", reasonRaw)
	approverRaw, ok := waitNode.OutputVariables.Load("approver")
	require.True(t, ok)
	require.Equal(t, "approver=test-user", approverRaw)
}

func TestApproveDAGRunStepMissingRequired(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := &ir.DAG{
		Name: "approval_required_dag",
		Type: ir.TypeGraph,
		Steps: []ir.Step{
			{
				Name: "wait-step",
				Approval: &ir.ApprovalConfig{
					Prompt:   "Please provide reason",
					Input:    []string{"reason"},
					Required: []string{"reason"},
				},
			},
			{
				Name:    "after-wait",
				Depends: []string{"wait-step"},
			},
		},
	}
	dagRunID := "approval-required-run"
	seedLatestDAGRunStatus(
		t,
		server,
		dag,
		dagRunID,
		ir.Waiting,
		seedDAGRunStatusOptions{
			nodeStatuses: map[string]ir.NodeStatus{
				"wait-step": ir.NodeWaiting,
			},
		},
	)

	// Try to approve without required input - should fail
	_ = server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/approval_required_dag/%s/steps/wait-step/approve", dagRunID),
		api.ApproveStepRequest{},
	).ExpectStatus(http.StatusBadRequest).Send(t)
}

func TestRejectDAGRunStep(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := server.DAG(t, `name: rejection_test_dag
type: graph
steps:
  - name: wait-step
    run: "exit 0"
    approval:
      prompt: "Please approve"
  - name: after-wait
    depends: [wait-step]
    run: "echo should not run"`)
	ref := seedLatestDAGRunStatus(t, server, dag.DAG, "reject-waiting-run", ir.Waiting, seedDAGRunStatusOptions{
		nodeStatuses: map[string]ir.NodeStatus{
			"wait-step": ir.NodeWaiting,
		},
	})

	// Reject the wait step
	reason := "test rejection reason"
	rejectResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/wait-step/reject", ref.Name, ref.ID),
		api.RejectStepRequest{Reason: &reason},
	).ExpectStatus(http.StatusOK).Send(t)

	var rejectBody api.RejectDAGRunStep200JSONResponse
	rejectResp.Unmarshal(t, &rejectBody)
	require.Equal(t, api.DAGRunId(ref.ID), rejectBody.DagRunId)
	require.Equal(t, "wait-step", rejectBody.StepName)

	// Verify DAG status is Rejected
	status := waitForStoredDAGRunStatus(t, server, ref.Name, ref.ID, 2*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Rejected
	})
	require.True(t, hasNodeWithStatus(status, "wait-step", ir.NodeRejected))
	require.Equal(t, reason, status.Nodes[0].RejectionReason)
}

func TestRescheduleDAGRunResolvesLatest(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "reschedule_latest_dag", MaxActiveRuns: 1},
		}
	}))

	dagSpec := `steps:
  - name: main
    run: "echo reschedule latest"`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "reschedule_latest_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/reschedule_latest_dag/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	require.Eventually(t, func() bool {
		url := fmt.Sprintf("/api/v1/dags/reschedule_latest_dag/dag-runs/%s", startBody.DagRunId)
		statusResp := server.Client().Get(url).Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	rescheduleResp := server.Client().Post(
		"/api/v1/dag-runs/reschedule_latest_dag/latest/reschedule",
		api.RescheduleDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var rescheduleBody api.RescheduleDAGRun200JSONResponse
	rescheduleResp.Unmarshal(t, &rescheduleBody)
	require.NotEmpty(t, rescheduleBody.DagRunId)
	require.True(t, rescheduleBody.Queued)

	test.ProcessQueuedInlineRun(t, server, "reschedule_latest_dag")

	require.Eventually(t, func() bool {
		url := fmt.Sprintf("/api/v1/dags/reschedule_latest_dag/dag-runs/%s", rescheduleBody.DagRunId)
		statusResp := server.Client().Get(url).Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)
}

func TestRescheduleDAGRunFromInlineStartUsesPersistedSnapshot(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "inline_reschedule_start", MaxActiveRuns: 1},
		}
	}))

	runID := test.CreateInlineDAGRunForReschedule(t, server, "inline_reschedule_start", false)
	assertRescheduleSpecSourceFlag(t, server, "inline_reschedule_start", runID, false)

	rescheduledRunID := rescheduleInlineDAGRun(t, server, "inline_reschedule_start", runID)
	test.ProcessQueuedInlineRun(t, server, "inline_reschedule_start")
	test.AssertInlineRescheduledRunParams(t, server, "inline_reschedule_start", rescheduledRunID)
}

func TestRescheduleDAGRunFromInlineEnqueueUsesPersistedSnapshot(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "inline_reschedule_enqueue", MaxActiveRuns: 1},
		}
	}))

	runID := test.CreateInlineDAGRunForReschedule(t, server, "inline_reschedule_enqueue", true)
	assertRescheduleSpecSourceFlag(t, server, "inline_reschedule_enqueue", runID, false)

	rescheduledRunID := rescheduleInlineDAGRun(t, server, "inline_reschedule_enqueue", runID)
	test.ProcessQueuedInlineRun(t, server, "inline_reschedule_enqueue")
	test.AssertInlineRescheduledRunParams(t, server, "inline_reschedule_enqueue", rescheduledRunID)
}

func TestRescheduleDAGRunUsesPersistedBaseConfigSnapshot(t *testing.T) {
	t.Parallel()
	dagName := "reschedule_base_snapshot"
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: dagName, MaxActiveRuns: 1},
		}
	}))

	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte(`
env:
  BASE_FROM_SNAPSHOT: old
`), 0600))

	dagSpec := `steps:
  - name: main
    run: echo "$BASE_FROM_SNAPSHOT"`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/start", dagName),
		api.ExecuteDAGJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	waitForDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	_, originalDAG := test.WaitForAttemptSnapshotWithDAG(t, server, dagName, startBody.DagRunId)
	require.Contains(t, string(originalDAG.BaseConfigData), "BASE_FROM_SNAPSHOT: old")

	require.NoError(t, os.WriteFile(server.Config.Paths.BaseConfig, []byte(`
env:
  BASE_FROM_SNAPSHOT: new
`), 0600))

	rescheduleResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/reschedule", dagName, startBody.DagRunId),
		api.RescheduleDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var rescheduleBody api.RescheduleDAGRun200JSONResponse
	rescheduleResp.Unmarshal(t, &rescheduleBody)
	require.NotEmpty(t, rescheduleBody.DagRunId)
	require.True(t, rescheduleBody.Queued)

	_, rescheduledDAG := test.WaitForAttemptSnapshotWithDAG(t, server, dagName, rescheduleBody.DagRunId)
	assert.Contains(t, string(rescheduledDAG.BaseConfigData), "BASE_FROM_SNAPSHOT: old")
	assert.NotContains(t, string(rescheduledDAG.BaseConfigData), "BASE_FROM_SNAPSHOT: new")
}

func TestRescheduleDAGRunCanUseCurrentDAGFile(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "reschedule_use_current_file", MaxActiveRuns: 1},
		}
	}))

	dagName := "reschedule_use_current_file"
	initialSpec := `queue: reschedule_use_current_file
params:
  - name: MESSAGE
    type: string
    required: true
steps:
  - name: main
    run: echo "${MESSAGE} stored snapshot"`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &initialSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startParams := `MESSAGE="hello world"`
	startResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/start", dagName),
		api.ExecuteDAGJSONRequestBody{Params: &startParams},
	).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	require.Eventually(t, func() bool {
		url := fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", dagName, startBody.DagRunId)
		statusResp := server.Client().Get(url).Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	currentSpec := `queue: reschedule_use_current_file
params:
  - name: MESSAGE
    type: string
    required: true
steps:
  - name: main
    run: echo "${MESSAGE} current file"`
	dagPath := filepath.Join(server.Config.Paths.DAGsDir, dagName+".yaml")
	resolvedDAGPath, err := filepath.EvalSymlinks(dagPath)
	require.NoError(t, err)
	assertRescheduleSpecSourceFlag(t, server, dagName, startBody.DagRunId, true)
	originalAttempt, originalDAG := test.WaitForAttemptSnapshotWithDAG(t, server, dagName, startBody.DagRunId)
	require.NotNil(t, originalAttempt)
	require.Equal(t, resolvedDAGPath, originalDAG.SourceFile)
	require.NoError(t, os.WriteFile(dagPath, []byte(currentSpec), 0o600))
	useCurrentDagFile := true

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/reschedule", dagName, startBody.DagRunId),
		api.RescheduleDAGRunJSONRequestBody{UseCurrentDagFile: &useCurrentDagFile},
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.RescheduleDAGRun200JSONResponse
	resp.Unmarshal(t, &body)
	require.NotEmpty(t, body.DagRunId)
	require.True(t, body.Queued)

	test.ProcessQueuedInlineRun(t, server, dagName)

	_, dag := test.WaitForAttemptSnapshotWithDAG(t, server, dagName, body.DagRunId)
	require.Contains(t, string(dag.YamlData), "current file")
	require.Equal(t, resolvedDAGPath, dag.SourceFile)

	rescheduledStatus := waitForStoredDAGRunStatus(t, server, dagName, body.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
	require.Contains(t, rescheduledStatus.ParamsList, "MESSAGE=hello world")
}

// The current file gives its own DAG name, which is not the name of a run
// started with --name: a new run takes the override, else the name of its run.
func TestRescheduleCurrentDAGFileName(t *testing.T) {
	t.Parallel()
	const (
		dagName = "reschedule_current_file_name"
		runName = dagName + "_run"
	)
	override := dagName + "_override"
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: dagName, MaxActiveRuns: 1}}
	}))

	spec := fmt.Sprintf("queue: %s\nsteps:\n  - name: main\n    run: echo done", dagName)
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	name := runName
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/start", dagName),
		api.ExecuteDAGJSONRequestBody{DagName: &name},
	).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	waitForStoredDAGRunStatus(t, server, runName, started.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	tests := []struct {
		name         string
		dagName      *string
		wantRunNamed string
	}{
		{name: "keeps the name of the run", wantRunNamed: runName},
		{name: "takes the override", dagName: &override, wantRunNamed: override},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useCurrentDagFile := true
			var rescheduled api.RescheduleDAGRun200JSONResponse
			server.Client().Post(
				fmt.Sprintf("/api/v1/dag-runs/%s/%s/reschedule", runName, started.DagRunId),
				api.RescheduleDAGRunJSONRequestBody{DagName: tt.dagName, UseCurrentDagFile: &useCurrentDagFile},
			).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &rescheduled)

			server.Client().Get(
				fmt.Sprintf("/api/v1/dag-runs/%s/%s", tt.wantRunNamed, rescheduled.DagRunId),
			).ExpectStatus(http.StatusOK).Send(t)

			// The queue rebuilds the stored DAG: the run keeps the name when it runs.
			test.ProcessQueuedInlineRun(t, server, dagName)
			waitForStoredDAGRunStatus(t, server, tt.wantRunNamed, rescheduled.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
				return status.Status == ir.Succeeded
			})
		})
	}
}

func TestRescheduleDAGRunRequiresQueuesEnabled(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = false
		cfg.Queues.Config = nil
	}))

	dagSpec := `steps:
  - name: main
    run: "echo reschedule disabled"`

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "reschedule_requires_queue_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post(
		"/api/v1/dags/reschedule_requires_queue_dag/start",
		api.ExecuteDAGJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	require.Eventually(t, func() bool {
		url := fmt.Sprintf("/api/v1/dags/reschedule_requires_queue_dag/dag-runs/%s", startBody.DagRunId)
		statusResp := server.Client().Get(url).Send(t)
		if statusResp.Response.StatusCode() != http.StatusOK {
			return false
		}

		var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
		statusResp.Unmarshal(t, &dagRunStatus)
		return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
	}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/reschedule", "reschedule_requires_queue_dag", startBody.DagRunId),
		api.RescheduleDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusBadRequest).Send(t)
}

func TestRetryDAGRunQueuesRetryForQueuedDAGs(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{
			{Name: "single-retry-queue", MaxActiveRuns: 1},
		}
	}))

	dag := server.DAG(t, `
name: single_retry_queue_dag
queue: single-retry-queue
steps:
  - name: main
    run: echo queued retry
`)

	server.Client().Post("/api/v1/profiles", api.CreateRuntimeProfileJSONRequestBody{
		Name: "prod",
	}).ExpectStatus(http.StatusCreated).Send(t)

	seedLatestDAGRunStatus(t, server, dag.DAG, "queued-run", ir.Failed, seedDAGRunStatusOptions{
		errorText:    "queued run failed",
		profileName:  "prod",
		triggerActor: "alice",
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", dag.Name, "queued-run"),
		api.RetryDAGRunJSONRequestBody{DagRunId: "queued-run"},
	).ExpectStatus(http.StatusOK).Send(t)

	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dag.Name, "queued-run"))
	require.NoError(t, err)

	status, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, status.Status)
	require.Equal(t, ir.TriggerTypeRetry, status.TriggerType)
	require.Equal(t, "prod", status.ProfileName)
	require.Equal(t, "alice", status.TriggerActor)
}

func TestRetryDAGRunRefusesRetryDisabledRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dag := server.DAG(t, `
name: retry_disabled_dag
steps:
  - name: main
    run: echo hi
`)
	seedLatestDAGRunStatus(t, server, dag.DAG, "task-run", ir.Failed, seedDAGRunStatusOptions{
		errorText:     "failed",
		retryDisabled: true,
	})

	stepName := "main"
	for _, body := range []api.RetryDAGRunJSONRequestBody{
		{DagRunId: "task-run"},
		{DagRunId: "task-run", StepName: &stepName},
	} {
		server.Client().Post(
			fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", dag.Name, "task-run"),
			body,
		).ExpectStatus(http.StatusConflict).Send(t)
	}

	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dag.Name, "task-run"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, status.Status)
	require.True(t, status.RetryDisabled)
}

func TestGetSubDAGRunsIncludesTopLevelDagEnqueueRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	parent := server.DAG(t, `
name: dag_enqueue_parent
steps:
  - name: enqueue-child
    run: echo queued
`)
	child := server.DAG(t, `
name: dag_enqueue_child
steps:
  - name: child
    run: echo child
`)

	parentRunID := "parent-run"
	childRunID := "child-run"
	seedLatestDAGRunStatus(t, server, parent.DAG, parentRunID, ir.Succeeded, seedDAGRunStatusOptions{
		subRuns: map[string][]ir.SubDAGRun{
			"enqueue-child": {{
				DAGRunID: childRunID,
				DAGName:  child.Name,
				Params:   "TARGET=async",
			}},
		},
	})
	seedLatestDAGRunStatus(t, server, child.DAG, childRunID, ir.Queued, seedDAGRunStatusOptions{})

	resp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs", parent.Name, parentRunID),
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.GetSubDAGRuns200JSONResponse
	resp.Unmarshal(t, &body)
	require.Len(t, body.SubRuns, 1)
	require.Equal(t, childRunID, body.SubRuns[0].DagRunId)
	require.Equal(t, api.Status(ir.Queued), body.SubRuns[0].Status)
	require.NotNil(t, body.SubRuns[0].DagName)
	require.Equal(t, child.Name, *body.SubRuns[0].DagName)
	require.NotNil(t, body.SubRuns[0].Params)
	require.Equal(t, "TARGET=async", *body.SubRuns[0].Params)
}

func TestUpdateSubDAGRunStepStatusHandlesTopLevelDagEnqueueRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	parent := &ir.DAG{
		Name: "dag_enqueue_status_parent",
		Steps: []ir.Step{
			{Name: "enqueue-child"},
		},
	}
	child := &ir.DAG{
		Name: "dag_enqueue_status_child",
		Steps: []ir.Step{
			{Name: "child"},
		},
	}
	parentRunID := "status-parent-run"
	childRunID := "status-child-run"
	seedLatestDAGRunStatus(t, server, parent, parentRunID, ir.Succeeded, seedDAGRunStatusOptions{
		subRuns: map[string][]ir.SubDAGRun{
			"enqueue-child": {{
				DAGRunID: childRunID,
				DAGName:  child.Name,
			}},
		},
	})
	seedLatestDAGRunStatus(t, server, child, childRunID, ir.Succeeded, seedDAGRunStatusOptions{})

	server.Client().Patch(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/%s/status", parent.Name, parentRunID, childRunID, "child"),
		api.UpdateSubDAGRunStepStatusJSONRequestBody{Status: api.NodeStatusFailed},
	).ExpectStatus(http.StatusOK).Send(t)

	status := waitForStoredDAGRunStatus(
		t,
		server,
		child.Name,
		childRunID,
		5*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Failed &&
				hasNodeWithStatus(status, "child", ir.NodeFailed)
		},
	)
	require.Equal(t, ir.Failed, status.Status)

	_, err := server.DAGRunRepository.FindSubAttempt(server.Context, ir.NewDAGRunRef(parent.Name, parentRunID), childRunID)
	require.Error(t, err)
}

func TestRejectSubDAGRunStepHandlesTopLevelDagEnqueueRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	parent := &ir.DAG{
		Name: "dag_enqueue_reject_parent",
		Steps: []ir.Step{
			{Name: "enqueue-child"},
		},
	}
	child := &ir.DAG{
		Name: "dag_enqueue_reject_child",
		Steps: []ir.Step{
			{
				Name: "wait-step",
				Approval: &ir.ApprovalConfig{
					Prompt: "Please approve",
				},
			},
		},
	}
	parentRunID := "reject-parent-run"
	childRunID := "reject-child-run"
	seedLatestDAGRunStatus(t, server, parent, parentRunID, ir.Succeeded, seedDAGRunStatusOptions{
		subRuns: map[string][]ir.SubDAGRun{
			"enqueue-child": {{
				DAGRunID: childRunID,
				DAGName:  child.Name,
			}},
		},
	})
	seedLatestDAGRunStatus(t, server, child, childRunID, ir.Waiting, seedDAGRunStatusOptions{
		nodeStatuses: map[string]ir.NodeStatus{
			"wait-step": ir.NodeWaiting,
		},
	})

	reason := "queued child rejected"
	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/%s/reject", parent.Name, parentRunID, childRunID, "wait-step"),
		api.RejectStepRequest{Reason: &reason},
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.RejectSubDAGRunStep200JSONResponse
	resp.Unmarshal(t, &body)
	require.Equal(t, api.DAGRunId(childRunID), body.DagRunId)
	require.Equal(t, "wait-step", body.StepName)

	status := waitForStoredDAGRunStatus(
		t,
		server,
		child.Name,
		childRunID,
		5*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Rejected &&
				hasNodeWithStatus(status, "wait-step", ir.NodeRejected)
		},
	)
	require.Equal(t, reason, status.Nodes[0].RejectionReason)
}

// Use the CLI for the source and ordinary Retry so both owners have released
// the run before Clear reads the persisted attempt through the API.
func TestClearAfterOrdinaryRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	t.Parallel()
	server := test.SetupServer(t)
	read := func(t *testing.T, dag test.DAG) *ir.DAGRunStatus {
		t.Helper()
		att, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(dag.Name, "run"))
		require.NoError(t, err)
		st, err := att.ReadStatusUncached(server.Context)
		require.NoError(t, err)
		return st
	}
	clearStep := func(t *testing.T, st *ir.DAGRunStatus, step string, downstream bool, recheck ...string) *ir.DAGRunStatus {
		t.Helper()
		path := fmt.Sprintf("/api/v1/dag-runs/%s/run/attempts/%s/clear", st.DAGRun().Name, st.AttemptID)
		node, err := st.NodeByName(step)
		require.NoError(t, err)
		req := api.ClearStepJSONRequestBody{StepName: step, ExecutionId: node.ExecutionID, IncludeDownstream: downstream}
		var preview, accepted api.ClearScope
		server.Client().Post(path, req).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &preview)
		require.Equal(t, []string{step}, preview.Clear)
		require.ElementsMatch(t, recheck, preview.Recheck)
		require.NotEmpty(t, preview.Confirmation)
		req.Confirmation = &preview.Confirmation
		server.Client().Post(path, req).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &accepted)
		require.NotNil(t, accepted.AttemptId)
		return waitForStoredDAGRunStatus(t, server, st.DAGRun().Name, "run", 10*time.Second, func(got *ir.DAGRunStatus) bool {
			return got.AttemptID == *accepted.AttemptId && got.Status.IsTerminal()
		})
	}

	for _, downstream := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked/downstream=%t", downstream), func(t *testing.T) {
			dag := server.DAG(t, fmt.Sprintf(`name: blocked-%t
type: graph
retry_policy:
  limit: 1
handler_on:
  failure:
    run: echo failure
steps:
  - name: a
    run: |
      if [ ! -f "%[2]s" ]; then touch "%[2]s"; exit 1; fi
  - name: b
    depends: [a]
    run: echo reopened
  - name: x
    run: echo independent
`, downstream, filepath.Join(t.TempDir(), "first")))
			out, err := test.RunBuiltCLICommand(t, server.Helper, nil, "start", "--run-id=run", dag.Location)
			require.Error(t, err, string(out))
			first := read(t, dag)
			require.Equal(t, ir.Failed, first.Status)
			require.NotEmpty(t, first.Nodes[1].UpstreamBlock)
			test.RunBuiltCLI(t, server.Helper, nil, "retry", "--run-id=run", "--step=a", dag.Location)
			retried := read(t, dag)
			require.Equal(t, ir.Succeeded, retried.Status)
			require.NotEqual(t, first.Nodes[0].ExecutionID, retried.Nodes[0].ExecutionID)
			require.Equal(t, ir.NodeAborted, retried.Nodes[1].Status)
			require.Equal(t, first.Nodes[1].UpstreamBlock, retried.Nodes[1].UpstreamBlock)
			require.Empty(t, retried.Nodes[1].ExecutionID)

			independent := clearStep(t, retried, "x", false)
			require.Equal(t, ir.NodeSucceeded, independent.Nodes[2].Status)
			require.NotEqual(t, retried.Nodes[2].ExecutionID, independent.Nodes[2].ExecutionID)
			require.Equal(t, ir.Succeeded, independent.Status, independent.Error)
			require.False(t, independent.AwaitsAutoRetry())
			require.Equal(t, ir.NodeNotStarted, independent.OnFailure.Status)
			require.Equal(t, ir.NodeAborted, independent.Nodes[1].Status)
			require.Equal(t, first.Nodes[1].UpstreamBlock, independent.Nodes[1].UpstreamBlock)
			require.Empty(t, independent.Nodes[1].ExecutionID)
			require.Eventually(t, func() bool {
				alive, err := server.ProcRepository.IsAttemptAlive(server.Context, dag.ProcGroup(), independent.DAGRun(), independent.AttemptID)
				return err == nil && !alive
			}, dagRunEventuallyTimeout(10*time.Second), 25*time.Millisecond)

			got := clearStep(t, independent, "a", downstream, "b")
			require.Equal(t, ir.Succeeded, got.Status)
			require.Equal(t, ir.NodeSucceeded, got.Nodes[1].Status)
			require.NotEmpty(t, got.Nodes[1].ExecutionID)
			require.Empty(t, got.Nodes[1].UpstreamBlock)
		})
	}

	for _, tc := range []struct {
		limit, used, calls int
		want               ir.Status
	}{
		{0, 0, 1, ir.Failed},
		{2, 0, 2, ir.Succeeded},
		{2, 1, 2, ir.Succeeded},
		{2, 2, 1, ir.Failed},
	} {
		t.Run(fmt.Sprintf("limit=%d/used=%d", tc.limit, tc.used), func(t *testing.T) {
			counter := filepath.Join(t.TempDir(), "calls")
			dag := server.DAG(t, fmt.Sprintf(`name: budget-%d-%d
type: graph
env:
  RETRY_LIMIT: "%[1]d"
steps:
  - name: a
    retry_policy:
      limit: ${RETRY_LIMIT}
      interval_sec: 0
    run: |
      echo call >> "%[3]s"
      count=$(wc -l < "%[3]s")
      if [ "$count" -le %[2]d ] || [ "$count" -eq %[4]d ]; then exit 1; fi
  - name: x
    run: echo unrelated
`, tc.limit, tc.used, counter, tc.used+2))
			test.RunBuiltCLI(t, server.Helper, nil, "start", "--run-id=run", dag.Location)
			first := read(t, dag)
			require.Equal(t, tc.used, first.Nodes[0].RetryCount)
			require.Equal(t, tc.limit, first.Nodes[0].Step.RetryPolicy.Limit)
			require.NotEmpty(t, first.Nodes[0].Step.RetryPolicy.LimitStr)
			test.RunBuiltCLI(t, server.Helper, nil, "retry", "--run-id=run", "--step=x", dag.Location)
			retried := read(t, dag)
			require.NotEqual(t, first.Nodes[1].ExecutionID, retried.Nodes[1].ExecutionID)
			require.Equal(t, first.Nodes[0].ExecutionID, retried.Nodes[0].ExecutionID)
			require.Equal(t, first.AttemptID, retried.Nodes[0].ExecutionAttemptID)
			require.Equal(t, tc.limit, retried.Nodes[0].Step.RetryPolicy.Limit)
			require.Equal(t, tc.used, retried.Nodes[0].RetryCount)
			got := clearStep(t, retried, "a", false)
			require.Equal(t, tc.want, got.Status, got.Error)
			require.Equal(t, tc.used+tc.calls-1, got.Nodes[0].RetryCount)
			require.Equal(t, tc.limit, got.Nodes[0].Step.RetryPolicy.Limit)
			require.NotEqual(t, retried.Nodes[0].ExecutionID, got.Nodes[0].ExecutionID)
			data, err := os.ReadFile(counter)
			require.NoError(t, err)
			require.Equal(t, tc.calls, strings.Count(string(data), "call\n")-(tc.used+1))
		})
	}
}

func TestRetryDAGRunStartsLocalRetrySubprocess(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	retryCommand := `
if [ "$PWD" != "$DAG_RUN_WORK_DIR" ]; then
  echo "wrong workdir: $PWD expected $DAG_RUN_WORK_DIR"
  exit 2
fi
if [ -f "$DAG_RUN_WORK_DIR/retry.marker" ]; then
  echo local retry
else
  touch "$DAG_RUN_WORK_DIR/retry.marker"
  exit 1
fi
`
	if runtime.GOOS == "windows" {
		retryCommand = `
if ((Get-Location).Path -ne $env:DAG_RUN_WORK_DIR) {
  Write-Output "wrong workdir: $((Get-Location).Path) expected $env:DAG_RUN_WORK_DIR"
  exit 2
}
$marker = Join-Path $env:DAG_RUN_WORK_DIR "retry.marker"
if (Test-Path $marker) {
  Write-Output "local retry"
} else {
  New-Item -ItemType File -Path $marker -Force | Out-Null
  exit 1
}
`
	}

	dagSpec := fmt.Sprintf(`
steps:
  - name: main
    run: |
%s
`, indentCommandBlock(retryCommand, 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "single_retry_local_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post(
		"/api/v1/dags/single_retry_local_dag/start",
		api.ExecuteDAGJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	failedStatus := waitForStoredDAGRunStatus(
		t,
		server,
		"single_retry_local_dag",
		startBody.DagRunId,
		15*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Failed
		},
	)
	require.NotEmpty(t, failedStatus.Nodes)
	sourceWorkDir := failedStatus.Nodes[0].WorkingDir
	require.NotEmpty(t, sourceWorkDir)

	staleWorkDir := filepath.Join(t.TempDir(), "stale-work")
	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef("single_retry_local_dag", startBody.DagRunId))
	require.NoError(t, err)
	persistedStatus, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	require.NotEmpty(t, persistedStatus.Nodes)
	persistedStatus.Nodes[0].WorkingDir = staleWorkDir
	require.NoError(t, attempt.Open(server.Context))
	require.NoError(t, attempt.Write(server.Context, *persistedStatus))
	require.NoError(t, attempt.Close(server.Context))

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", "single_retry_local_dag", "latest"),
		api.RetryDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	retriedStatus := waitForStoredDAGRunStatus(
		t,
		server,
		"single_retry_local_dag",
		startBody.DagRunId,
		15*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded
		},
	)
	require.NotEmpty(t, retriedStatus.Nodes)
	require.Equal(t, sourceWorkDir, retriedStatus.Nodes[0].WorkingDir)
	require.NotEqual(t, staleWorkDir, retriedStatus.Nodes[0].WorkingDir)
}

func TestTerminateDAGRunCancelsFailedAutoRetryPendingRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := server.DAG(t, `
name: cancel_failed_retry_dag
retry_policy:
  limit: 3
  interval_sec: 60
steps:
  - name: main
    run: "echo fail"
`)

	ref := seedLatestDAGRunStatus(
		t,
		server,
		dag.DAG,
		"cancel-failed-run",
		ir.Failed,
		seedDAGRunStatusOptions{
			autoRetryCount: 1,
			errorText:      "step failed",
		},
	)

	_ = server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/stop", dag.Name, ref.ID),
		nil,
	).ExpectStatus(http.StatusOK).Send(t)

	persisted := test.ReadRunStatus(server.Context, t, server.DAGRunRepository, ref)
	require.Equal(t, ir.Aborted, persisted.Status)
	require.Equal(t, 1, persisted.AutoRetryCount)
	require.Equal(t, 3, persisted.AutoRetryLimit)
	require.Equal(t, "step failed", persisted.Error)
	require.Len(t, persisted.Nodes, 1)
	require.Equal(t, ir.NodeFailed, persisted.Nodes[0].Status)

	resp := server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", dag.Name, ref.ID)).
		ExpectStatus(http.StatusOK).
		Send(t)

	var body api.GetDAGRunDetails200JSONResponse
	resp.Unmarshal(t, &body)
	require.Equal(t, api.Status(ir.Aborted), body.DagRunDetails.Status)
}

func TestTerminateDAGRunRejectsFailedRunWithoutPendingAutoRetry(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := server.DAG(t, `
name: cancel_failed_retry_exhausted_dag
retry_policy:
  limit: 3
  interval_sec: 60
steps:
  - name: main
    run: "echo fail"
`)

	ref := seedLatestDAGRunStatus(
		t,
		server,
		dag.DAG,
		"cancel-failed-exhausted-run",
		ir.Failed,
		seedDAGRunStatusOptions{
			autoRetryCount: 3,
			errorText:      "still failed",
		},
	)

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/stop", dag.Name, ref.ID),
		nil,
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var errBody api.Error
	resp.Unmarshal(t, &errBody)
	require.Equal(t, api.ErrorCodeBadRequest, errBody.Code)
	require.Contains(t, errBody.Message, "not pending auto-retry")

	persisted := test.ReadRunStatus(server.Context, t, server.DAGRunRepository, ref)
	require.Equal(t, ir.Failed, persisted.Status)
	require.Equal(t, 3, persisted.AutoRetryCount)
}

// A stopped human-task run ends aborted without running its remaining steps,
// and its task can no longer be completed.
func TestTerminateDAGRunStopsWaitingRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := `steps:
  - id: review
    action: human.task
    with:
      prompt: "Confirm the release"
  - id: publish
    depends: review
    run: echo publish`
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "stop_waiting_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/stop_waiting_dag/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	waitForStoredDAGRunStatus(t, server, "stop_waiting_dag", startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Waiting && hasNodeWithStatus(status, "review", ir.NodeWaiting)
	})

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/stop_waiting_dag/%s/stop", startBody.DagRunId), nil,
	).ExpectStatus(http.StatusOK).Send(t)

	persisted := test.ReadRunStatus(server.Context, t, server.DAGRunRepository,
		ir.NewDAGRunRef("stop_waiting_dag", startBody.DagRunId))
	require.Equal(t, ir.Aborted, persisted.Status)
	require.True(t, hasNodeWithStatus(persisted, "review", ir.NodeAborted))
	require.True(t, hasNodeWithStatus(persisted, "publish", ir.NodeNotStarted))

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/stop_waiting_dag/%s/human-tasks/review/complete", startBody.DagRunId),
		map[string]any{},
	).ExpectStatus(http.StatusConflict).Send(t)
}

// Only the root run ends a waiting checkpoint; a stopped child would leave its
// parent waiting on a run that never continues.
func TestTerminateDAGRunRejectsWaitingSubRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := server.DAG(t, `
name: stop_waiting_child_dag
steps:
  - name: approve
    run: "echo approve"
    approval:
      prompt: "Approve"
`)

	ref := seedLatestDAGRunStatus(t, server, dag.DAG, "stop-waiting-child", ir.Waiting, seedDAGRunStatusOptions{
		parentRef:    ir.NewDAGRunRef("parent_dag", "parent-run"),
		nodeStatuses: map[string]ir.NodeStatus{"approve": ir.NodeWaiting},
	})

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/stop", dag.Name, ref.ID),
		nil,
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var errBody api.Error
	resp.Unmarshal(t, &errBody)
	require.Contains(t, errBody.Message, "root dag-run")
	require.Equal(t, ir.Waiting, test.ReadRunStatus(server.Context, t, server.DAGRunRepository, ref).Status)
}

func TestExecuteDAGSync(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dagSpec := syncSuccessDagSpec()

	// Create a new DAG
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sync_test_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Execute synchronously with timeout
	timeout := dagRunSyncTimeoutSeconds()
	statusCode, responseBody := postJSONWithConservativeTransport(t, server, "/api/v1/dags/sync_test_dag/start-sync", api.ExecuteDAGSyncJSONRequestBody{
		Timeout: timeout,
	})
	require.Equal(t, http.StatusOK, statusCode, "unexpected status code")

	var syncBody api.ExecuteDAGSync200JSONResponse
	require.NoError(t, json.Unmarshal(responseBody, &syncBody))

	// Verify the response contains full DAGRunDetails
	require.NotEmpty(t, syncBody.DagRun.DagRunId)
	require.Equal(t, "sync_test_dag", syncBody.DagRun.Name)
	require.Equal(t, api.Status(ir.Succeeded), syncBody.DagRun.Status)
	require.Equal(t, api.StatusLabel("succeeded"), syncBody.DagRun.StatusLabel)
	require.NotNil(t, syncBody.DagRun.Nodes)
	require.Len(t, syncBody.DagRun.Nodes, 1)
	require.Equal(t, "echo-step", syncBody.DagRun.Nodes[0].Step.Name)
}

func TestExecuteDAGSyncTimeout(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	releaseFile := filepath.Join(t.TempDir(), "sync-timeout.release")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
	})

	// Create a DAG with a step that takes longer than the timeout
	dagSpec := fmt.Sprintf(`steps:
  - name: slow-step
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(releaseFile), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sync_timeout_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Execute synchronously with a very short timeout (1 second)
	timeout := 1
	syncResp := server.Client().Post("/api/v1/dags/sync_timeout_dag/start-sync", api.ExecuteDAGSyncJSONRequestBody{
		Timeout: timeout,
	}).ExpectStatus(http.StatusRequestTimeout).Send(t)

	var errBody api.TimeoutError
	syncResp.Unmarshal(t, &errBody)
	require.Equal(t, api.ErrorCodeTimeout, errBody.Code)
	require.Contains(t, errBody.Message, "timeout")
	require.Contains(t, errBody.Message, "DAG run continues in background")
	require.NotEmpty(t, errBody.DagRunId, "408 response should include dagRunId for tracking")

	require.NoError(t, os.WriteFile(releaseFile, []byte("ok"), 0600))
	waitForDAGRunStatus(t, server, "sync_timeout_dag", errBody.DagRunId, 15*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestExecuteDAGSyncWithWaitingStatus(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	// Create a DAG with approval step that will wait for approval
	dagSpec := fmt.Sprintf(`steps:
  - name: wait-step
    run: %q
    approval:
      prompt: "Approve this"`, "exit 0")

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sync_waiting_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Execute synchronously - should return when DAG reaches waiting status
	timeout := 30
	syncResp := server.Client().Post("/api/v1/dags/sync_waiting_dag/start-sync", api.ExecuteDAGSyncJSONRequestBody{
		Timeout: timeout,
	}).ExpectStatus(http.StatusOK).Send(t)

	var syncBody api.ExecuteDAGSync200JSONResponse
	syncResp.Unmarshal(t, &syncBody)

	// Should return with waiting status (not timeout)
	require.NotEmpty(t, syncBody.DagRun.DagRunId)
	require.Equal(t, api.Status(ir.Waiting), syncBody.DagRun.Status)
	require.Equal(t, api.StatusLabel("waiting"), syncBody.DagRun.StatusLabel)
}

type seedDAGRunStatusOptions struct {
	autoRetryCount int
	errorText      string
	parentRef      ir.DAGRunRef
	paramsList     []string
	profileName    string
	triggerActor   string
	retryDisabled  bool
	nodeStatuses   map[string]ir.NodeStatus
	subRuns        map[string][]ir.SubDAGRun
}

func seedLatestDAGRunStatus(
	t *testing.T,
	server test.Server,
	dag *ir.DAG,
	dagRunID string,
	status ir.Status,
	opts seedDAGRunStatusOptions,
) ir.DAGRunRef {
	t.Helper()

	attempt, err := server.DAGRunRepository.CreateAttempt(
		server.Context,
		dag,
		time.Now().Add(-2*time.Minute),
		dagRunID,
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	ref := ir.NewDAGRunRef(dag.Name, dagRunID)
	statusOptions := []ir.StatusOption{
		ir.WithAttemptID(attempt.ID()),
		ir.WithHierarchyRefs(ref, opts.parentRef),
		ir.WithAutoRetryCount(opts.autoRetryCount),
		ir.WithError(opts.errorText),
	}
	if opts.profileName != "" {
		statusOptions = append(statusOptions, ir.WithRuntimeProfile(opts.profileName, "", nil))
	}
	if opts.retryDisabled {
		statusOptions = append(statusOptions, ir.WithRetryDisabled(true))
	}
	if opts.triggerActor != "" {
		statusOptions = append(statusOptions, ir.WithTriggerActor(opts.triggerActor))
	}
	if (!status.IsActive() && status != ir.NotStarted) || status == ir.Waiting {
		statusOptions = append(statusOptions, ir.WithFinishedAt(time.Now().Add(-time.Minute)))
	}

	dagRunStatus := ir.NewStatusBuilder(dag).Create(
		dagRunID,
		status,
		0,
		time.Now().Add(-2*time.Minute),
		statusOptions...,
	)
	if len(opts.paramsList) > 0 {
		dagRunStatus.ParamsList = append([]string(nil), opts.paramsList...)
	}
	if len(dagRunStatus.Nodes) > 0 && status == ir.Failed {
		dagRunStatus.Nodes[0].Status = ir.NodeFailed
		dagRunStatus.Nodes[0].FinishedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))
		dagRunStatus.Nodes[0].Error = opts.errorText
	}
	for stepName, nodeStatus := range opts.nodeStatuses {
		found := false
		for _, node := range dagRunStatus.Nodes {
			if node.Step.Name != stepName {
				continue
			}
			node.Status = nodeStatus
			found = true
			break
		}
		require.Truef(t, found, "seeded DAG-run status step %q not found", stepName)
	}
	for stepName, subRuns := range opts.subRuns {
		found := false
		for _, node := range dagRunStatus.Nodes {
			if node.Step.Name != stepName {
				continue
			}
			node.SubRuns = append([]ir.SubDAGRun(nil), subRuns...)
			found = true
			break
		}
		require.Truef(t, found, "seeded DAG-run status step %q not found", stepName)
	}

	require.NoError(t, attempt.Open(server.Context))
	require.NoError(t, attempt.Write(server.Context, dagRunStatus))
	require.NoError(t, attempt.Close(server.Context))

	return ref
}

func TestUpdateDAGRunStepStatusRecomputesAggregateStatus(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	dag := &ir.DAG{
		Name: "manual_step_status_aggregate",
		Steps: []ir.Step{
			{Name: "step1"},
			{Name: "step2"},
		},
	}
	const dagRunID = "manual-step-status-run"
	seedLatestDAGRunStatus(
		t,
		server,
		dag,
		dagRunID,
		ir.Succeeded,
		seedDAGRunStatusOptions{
			nodeStatuses: map[string]ir.NodeStatus{
				"step1": ir.NodeSucceeded,
				"step2": ir.NodeSucceeded,
			},
		},
	)

	server.Client().Patch(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/%s/status", dag.Name, dagRunID, "step1"),
		api.UpdateDAGRunStepStatusJSONRequestBody{Status: api.NodeStatusFailed},
	).ExpectStatus(http.StatusOK).Send(t)

	status := waitForStoredDAGRunStatus(
		t,
		server,
		dag.Name,
		dagRunID,
		5*time.Second,
		func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Failed &&
				hasNodeWithStatus(status, "step1", ir.NodeFailed)
		},
	)
	require.Equal(t, ir.Failed, status.Status)
}

func TestDeleteDAGRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dag := &ir.DAG{Name: "delete_run_dag"}
	ref := seedLatestDAGRunStatus(
		t,
		server,
		dag,
		"delete-run-1",
		ir.Succeeded,
		seedDAGRunStatusOptions{},
	)

	server.Client().Delete(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s", ref.Name, ref.ID),
	).ExpectStatus(http.StatusNoContent).Send(t)

	_, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)

	server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s", ref.Name, ref.ID),
	).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestDeleteDAGRunRejectsLatestAlias(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	resp := server.Client().Delete(
		"/api/v1/dag-runs/delete_run_dag/latest",
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var body api.Error
	resp.Unmarshal(t, &body)
	require.Equal(t, api.ErrorCodeBadRequest, body.Code)
	require.Contains(t, body.Message, "latest cannot be used")
}

func TestDeleteDAGRunRejectsActiveRun(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	dag := &ir.DAG{Name: "delete_active_run_dag"}
	ref := seedLatestDAGRunStatus(
		t,
		server,
		dag,
		"active-run-1",
		ir.Running,
		seedDAGRunStatusOptions{},
	)

	resp := server.Client().Delete(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s", ref.Name, ref.ID),
	).ExpectStatus(http.StatusBadRequest).Send(t)

	var body api.Error
	resp.Unmarshal(t, &body)
	require.Equal(t, api.ErrorCodeBadRequest, body.Code)
	require.Contains(t, body.Message, "stop or dequeue it before deleting")

	_, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
	require.NoError(t, err)
}

func indentCommandBlock(command string, spaces int) string {
	trimmed := strings.Trim(command, "\n")
	if trimmed == "" {
		return ""
	}

	prefix := strings.Repeat(" ", spaces)
	lines := strings.Split(trimmed, "\n")
	return prefix + strings.Join(lines, "\n"+prefix)
}

func rescheduleInlineDAGRun(t *testing.T, server test.Server, dagName, dagRunID string) string {
	t.Helper()

	resp := server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/reschedule", dagName, dagRunID),
		api.RescheduleDAGRunJSONRequestBody{},
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.RescheduleDAGRun200JSONResponse
	resp.Unmarshal(t, &body)
	require.NotEmpty(t, body.DagRunId)
	require.True(t, body.Queued)
	return body.DagRunId
}

func assertRescheduleSpecSourceFlag(t *testing.T, server test.Server, dagName, dagRunID string, want bool) {
	t.Helper()

	resp := server.Client().Get(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, dagRunID),
	).ExpectStatus(http.StatusOK).Send(t)

	var body api.GetDAGRunDetails200JSONResponse
	resp.Unmarshal(t, &body)
	got := body.DagRunDetails.SpecFromFile != nil && *body.DagRunDetails.SpecFromFile
	require.Equal(t, want, got)
}

func TestExecuteDAGSyncSingleton(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	releaseFile := filepath.Join(t.TempDir(), "sync-singleton.release")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
	})

	// Create a DAG with a slow step
	dagSpec := fmt.Sprintf(`steps:
  - name: slow-step
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(releaseFile), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "sync_singleton_dag",
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Start the DAG asynchronously first
	startResp := server.Client().Post("/api/v1/dags/sync_singleton_dag/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	// Try to start another sync execution with singleton mode - should fail with 409
	singleton := true
	timeout := 30
	_ = server.Client().Post("/api/v1/dags/sync_singleton_dag/start-sync", api.ExecuteDAGSyncJSONRequestBody{
		Timeout:   timeout,
		Singleton: &singleton,
	}).ExpectStatus(http.StatusConflict).Send(t)

	require.NoError(t, os.WriteFile(releaseFile, []byte("ok"), 0600))
	waitForDAGRunStatus(t, server, "sync_singleton_dag", startBody.DagRunId, 15*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})
}

func TestListDAGRunsFilterByLabels(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	// Create DAGs with different labels
	dagSpecProd := `labels:
  - prod
  - critical
steps:
  - name: main
    run: "echo prod-critical"`

	dagSpecDev := `labels:
  - dev
  - critical
steps:
  - name: main
    run: "echo dev-critical"`

	dagSpecTest := `labels:
  - test
steps:
  - name: main
    run: "echo test-only"`

	// Create the DAGs
	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "label_filter_prod",
		Spec: &dagSpecProd,
	}).ExpectStatus(http.StatusCreated).Send(t)

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "label_filter_dev",
		Spec: &dagSpecDev,
	}).ExpectStatus(http.StatusCreated).Send(t)

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "label_filter_test",
		Spec: &dagSpecTest,
	}).ExpectStatus(http.StatusCreated).Send(t)

	// Start DAG runs for each
	var prodRunId, devRunId, testRunId string

	startResp := server.Client().Post("/api/v1/dags/label_filter_prod/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	prodRunId = startBody.DagRunId

	startResp = server.Client().Post("/api/v1/dags/label_filter_dev/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	startResp.Unmarshal(t, &startBody)
	devRunId = startBody.DagRunId

	startResp = server.Client().Post("/api/v1/dags/label_filter_test/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)
	startResp.Unmarshal(t, &startBody)
	testRunId = startBody.DagRunId

	// Wait for all runs to complete
	for _, pair := range []struct {
		name  string
		runId string
	}{
		{"label_filter_prod", prodRunId},
		{"label_filter_dev", devRunId},
		{"label_filter_test", testRunId},
	} {
		require.Eventually(t, func() bool {
			url := fmt.Sprintf("/api/v1/dags/%s/dag-runs/%s", pair.name, pair.runId)
			statusResp := server.Client().Get(url).Send(t)
			if statusResp.Response.StatusCode() != http.StatusOK {
				return false
			}
			var dagRunStatus api.GetDAGDAGRunDetails200JSONResponse
			statusResp.Unmarshal(t, &dagRunStatus)
			return dagRunStatus.DagRun.Status == api.Status(ir.Succeeded)
		}, dagRunEventuallyTimeout(10*time.Second), 50*time.Millisecond)
	}

	fetchNamesByLabels := func(labels string) map[string]bool {
		listResp := server.Client().Get("/api/v1/dag-runs?labels=" + labels).
			ExpectStatus(http.StatusOK).Send(t)
		var listBody api.ListDAGRuns200JSONResponse
		listResp.Unmarshal(t, &listBody)

		names := make(map[string]bool, len(listBody.DagRuns))
		for _, run := range listBody.DagRuns {
			names[run.Name] = true
		}
		return names
	}

	requireFilterEventually := func(labels string, wantPresent, wantAbsent []string) {
		require.Eventually(t, func() bool {
			names := fetchNamesByLabels(labels)
			for _, name := range wantPresent {
				if !names[name] {
					return false
				}
			}
			for _, name := range wantAbsent {
				if names[name] {
					return false
				}
			}
			return true
		}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
	}

	requireFilterEventually("critical", []string{"label_filter_prod", "label_filter_dev"}, []string{"label_filter_test"})
	requireFilterEventually("prod,critical", []string{"label_filter_prod"}, []string{"label_filter_dev", "label_filter_test"})
	requireFilterEventually("nonexistent", nil, []string{"label_filter_prod", "label_filter_dev", "label_filter_test"})
	requireFilterEventually("test", []string{"label_filter_test"}, []string{"label_filter_prod", "label_filter_dev"})
	requireFilterEventually("CRITICAL", []string{"label_filter_prod", "label_filter_dev"}, []string{"label_filter_test"})
	requireFilterEventually("critical,!dev", []string{"label_filter_prod"}, []string{"label_filter_dev", "label_filter_test"})

	// A malformed term is rejected instead of silently matching nothing.
	resp := server.Client().Get("/api/v1/dag-runs?labels=critical,env%3D%3Dprod").
		ExpectStatus(http.StatusBadRequest).Send(t)
	var errResp api.Error
	resp.Unmarshal(t, &errResp)
	require.Equal(t, api.ErrorCodeBadRequest, errResp.Code)
	require.Contains(t, errResp.Message, `invalid label filter "env==prod"`)
}

func TestListDAGRunsFilterByPartialName(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	spec := `steps:
  - name: main
    run: "echo search"`

	for idx, dagName := range []string{
		"test-params-flag",
		"other-dag",
		"alpha-test-case",
	} {
		dag := server.DAG(t, fmt.Sprintf("name: %s\n%s", dagName, spec))
		seedLatestDAGRunStatus(
			t,
			server,
			dag.DAG,
			fmt.Sprintf("search-run-%d", idx),
			ir.Succeeded,
			seedDAGRunStatusOptions{},
		)
	}

	require.Eventually(t, func() bool {
		resp := server.Client().Get("/api/v1/dag-runs?name=test").
			ExpectStatus(http.StatusOK).Send(t)

		var body api.ListDAGRuns200JSONResponse
		resp.Unmarshal(t, &body)

		names := make(map[string]bool)
		for _, run := range body.DagRuns {
			names[run.Name] = true
		}

		return names["test-params-flag"] && names["alpha-test-case"] && !names["other-dag"]
	}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
}

func TestListDAGRunsByNameRemainsExact(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)

	spec := `steps:
  - name: main
    run: "echo search"`

	for idx, dagName := range []string{
		"test-params-flag",
		"alpha-test-case",
	} {
		dag := server.DAG(t, fmt.Sprintf("name: %s\n%s", dagName, spec))
		seedLatestDAGRunStatus(
			t,
			server,
			dag.DAG,
			fmt.Sprintf("exact-run-%d", idx),
			ir.Succeeded,
			seedDAGRunStatusOptions{},
		)
	}

	require.Eventually(t, func() bool {
		resp := server.Client().Get("/api/v1/dag-runs/test-params-flag").
			ExpectStatus(http.StatusOK).Send(t)

		var body api.ListDAGRunsByName200JSONResponse
		resp.Unmarshal(t, &body)

		if len(body.DagRuns) == 0 {
			return false
		}
		for _, run := range body.DagRuns {
			if run.Name != "test-params-flag" {
				return false
			}
		}
		return true
	}, dagRunEventuallyTimeout(5*time.Second), 50*time.Millisecond)
}

func TestGetDAGRunDetailsExposesLocalProcessWhileRunning(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	release := newHoldFile(t)

	dagName := "local_process_dag"
	dagSpec := fmt.Sprintf(`steps:
  - name: long-step
    run: |
%s`, indentCommandBlock(holdUntilFileExistsCommand(release), 6))

	_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &dagSpec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	startResp := server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.NotEmpty(t, startBody.DagRunId)

	stored := waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Running && hasRunProcessIdentity(status)
	})

	details := requireDAGRunDetails(t, server, dagName, startBody.DagRunId)
	require.NotNil(t, details.DagRunDetails.Process)
	require.Equal(t, int(stored.PID), details.DagRunDetails.Process.Pid)
	require.Equal(t, stored.PIDStartedAt, details.DagRunDetails.Process.StartedAtMs)

	// The reported pair must identify the live process, using the comparison a
	// caller makes before attributing anything to this DAG-run.
	matched, _, ok := procutil.MatchesStartTime(details.DagRunDetails.Process.Pid, details.DagRunDetails.Process.StartedAtMs)
	require.True(t, ok)
	require.True(t, matched)

	releaseHoldFile(t, release)
	waitForStoredDAGRunStatus(t, server, dagName, startBody.DagRunId, 10*time.Second, func(status *ir.DAGRunStatus) bool {
		return status.Status == ir.Succeeded
	})

	finished := requireDAGRunDetails(t, server, dagName, startBody.DagRunId)
	require.Nil(t, finished.DagRunDetails.Process, "a finished DAG-run names a process that has exited")
}
