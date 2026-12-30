// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec017_built_in_run_context_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// A step reads the files beside its DAG through DAG_DIR, in a folder whose
// name has a space, and a script finds the files beside it and above it. A
// plain path lands in the folder of the run, and the folder of the DAG stays
// as it was.
func TestDAGDir(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("my dags/etl/scripts/load.sh",
		". \"$(dirname \"$0\")/common.sh\"\n. \"$(dirname \"$0\")/../../lib/lib.sh\"\necho \"$COMMON $LIB\"\n")
	dagu.WriteFile("my dags/etl/scripts/common.sh", "COMMON=common\n")
	dagu.WriteFile("my dags/lib/lib.sh", "LIB=lib\n")
	dagu.WriteFile("my dags/etl/sql/daily.sql", "select 1;\n")
	dagu.WriteFile("my dags/etl/etl.yaml", `steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh" > out.csv
  - id: report
    depends: load
    env:
      - SQL: ${context.paths.dag_dir}/sql/daily.sql
    run: cat "$SQL" out.csv > "${context.paths.dag_dir}/../report.txt"
`)

	dagu.Run("start", "my dags/etl/etl.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("my dags/report.txt", "select 1;\ncommon lib\n")
	dagu.ExpectNoFile("my dags/etl/out.csv")
}

// Two runs at the same time write out.csv, and each reads its own.
func TestDAGDirConcurrentRuns(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.Mkdir("started")
	// Each run waits until both have started, so the two overlap.
	dagu.WriteFile("etl/write.yaml", `max_active_runs: 2
steps:
  - id: write
    run: |
      echo "$DAG_RUN_ID" > out.csv
      touch "$DAG_DIR/../started/$DAG_RUN_ID"
      i=0
      until [ -e "$DAG_DIR/../started/first" ] && [ -e "$DAG_DIR/../started/second" ]; do
        i=$((i + 1)); [ "$i" -lt 600 ] || exit 2; sleep 0.1
      done
      test "$(cat out.csv)" = "$DAG_RUN_ID"
`)

	home := homeEnv(t)
	runs := []*harness.Process{
		dagu.StartWithEnv(home, "start", "--run-id=first", "etl/write.yaml"),
		dagu.StartWithEnv(home, "start", "--run-id=second", "etl/write.yaml"),
	}
	for _, run := range runs {
		<-run.Done()
		require.Equal(t, 0, run.ExitCode(), run.FailureOutput())
	}
	dagu.ExpectNoFile("etl/out.csv")
}

// A retry runs the script as it is now. A retry after the DAG file moved
// fails before its first step.
func TestDAGDirRetry(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("etl/check.sh", "exit 1\n")
	dagu.WriteFile("etl/check.yaml", "steps:\n  - id: check\n    run: sh \"$DAG_DIR/check.sh\"\n")

	home := homeEnv(t)
	dagu.RunWithEnv(home, "start", "--run-id=fixed", "etl/check.yaml").ExpectExitCode(1)
	dagu.WriteFile("etl/check.sh", "exit 0\n")
	dagu.RunWithEnv(home, "retry", "--run-id=fixed", "etl/check.yaml").ExpectExitCode(0)

	dagu.RunWithEnv(home, "start", "--run-id=moved", "etl/check.yaml").ExpectExitCode(0)
	require.NoError(t, os.Rename(dagu.ProjectPath("etl/check.yaml"), dagu.ProjectPath("check.yaml")))
	retry := dagu.RunWithEnv(home, "retry", "--run-id=moved", "check")
	retry.ExpectExitCode(1)
	retry.ExpectStderrContains("the DAG uses DAG_DIR, but its file is no longer at "+dagu.ProjectPath("etl/check.yaml"),
		"Start a new run of the DAG from where it is now")
}

// A DAG that sets DAG_DIR keeps its value, and the reference still names the
// folder of the DAG.
func TestDAGDirOfTheDAG(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("etl/own.yaml", `env:
  - DAG_DIR: /opt/etl
steps:
  - id: show
    run: echo "$DAG_DIR ${context.paths.dag_dir}" > "${context.paths.dag_dir}/../own.txt"
`)

	dagu.Run("start", "etl/own.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("own.txt", "/opt/etl "+dagu.ProjectPath("etl")+"\n")
}

// A child run gets the folder of its own DAG file, and a DAG in the file of
// its parent the folder of the parent.
func TestDAGDirOfChildRuns(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags")}
	dagu.WriteFile("dags/shared/child.yaml", "steps:\n  - id: show\n    run: echo \"$DAG_DIR\" > \"$DAG_DIR/../child.txt\"\n")
	dagu.WriteFile("dags/etl/parent.yaml", `steps:
  - id: own
    call: shared/child
  - id: local
    call: inner
---
name: inner
steps:
  - id: show
    run: echo "$DAG_DIR" > "$DAG_DIR/../inner.txt"
`)

	dagu.RunWithEnv(env, "start", "dags/etl/parent.yaml").ExpectExitCode(0)
	requireSameDir(t, dagu.ProjectPath("dags/shared"), dagu.ProjectPath("dags/child.txt"))
	requireSameDir(t, dagu.ProjectPath("dags/etl"), dagu.ProjectPath("dags/inner.txt"))
}

// requireSameDir requires that the folder named in the file at path is want,
// which a link may lead to.
func requireSameDir(t *testing.T, want, path string) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(strings.TrimSpace(string(data)))
	require.NoError(t, err)
	want, err = filepath.EvalSymlinks(want)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// For a DAG file reached through a symbolic link, DAG_DIR is the folder from
// which a relative working_dir starts.
func TestDAGDirThroughLink(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.Mkdir("linked/data")
	dagu.WriteFile("real/etl.yaml", `working_dir: data
steps:
  - id: where
    run: test "$PWD" = "$DAG_DIR/data"
`)
	require.NoError(t, os.Symlink(dagu.ProjectPath("real/etl.yaml"), dagu.ProjectPath("linked/etl.yaml")))

	dagu.Run("start", "linked/etl.yaml").ExpectExitCode(0)
}

// A DAG sent as text over the REST API has no file, so a run of it, a queued
// run of it, and a run of a DAG in its text fail before their first step.
func TestDAGDirWithoutFile(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	base := startServer(t, dagu, homeEnv(t))

	const (
		load   = `steps:\n  - id: load\n    run: sh \"$DAG_DIR/scripts/load.sh\"\n`
		noFile = "the DAG uses DAG_DIR, but it has no file, so it has no folder.\n" +
			"Run it from a DAG file, or set the folder in env and use $DAG_DIR, such as: env: {DAG_DIR: /path/to/files}"
	)
	for _, tt := range []struct{ name, path, spec string }{
		{name: "run", path: "/dag-runs", spec: load},
		{name: "queued", path: "/dag-runs/enqueue", spec: load},
		{name: "parent", path: "/dag-runs", spec: `steps:\n  - call: child\n---\nname: child\n` + load},
	} {
		code, body := request(t, http.MethodPost, base+tt.path, `{"name": "`+tt.name+`", "spec": "`+tt.spec+`"}`)
		require.Equal(t, http.StatusOK, code, body)
		var started struct{ DagRunID string }
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		run := waitForRun(t, base+"/dag-runs/"+tt.name+"/"+started.DagRunID, "failed")
		if tt.name == "parent" {
			require.Len(t, run.Nodes, 1)
			require.Len(t, run.Nodes[0].SubRuns, 1)
			run = waitForRun(t, base+"/dag-runs/parent/"+started.DagRunID+"/sub-dag-runs/"+run.Nodes[0].SubRuns[0].DagRunID,
				"failed")
		}
		require.Contains(t, run.Error, noFile, tt.name)
		require.Len(t, run.Nodes, 1, tt.name)
		require.Equal(t, "not_started", run.Nodes[0].StatusLabel, tt.name)
	}
}

// A text edited for a retry has no file, but keeps the folder of the run whose
// text it edits, also when the retry waits in a queue, and gives it to a DAG
// in its text.
func TestDAGDirEditRetry(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.MkdirAll(home, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"),
		[]byte("queues:\n  enabled: true\n  config:\n    - name: shared\n      max_active_runs: 1\n"), 0o600))
	env := []string{"DAGU_HOME=" + home}
	const typo = `queue: shared
steps:
  - id: load
    run: sh "$DAG_DIR/scripts/lod.sh" > "$DAG_DIR/out.txt"
  - id: copy
    depends: load
    call: child
---
name: child
steps:
  - id: copy
    run: cp "$DAG_DIR/out.txt" "$DAG_DIR/child.txt"
`
	dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	dagu.WriteFile("etl/fix.yaml", typo)
	dagu.RunWithEnv(env, "start", "--run-id=typo", "etl/fix.yaml").ExpectExitCode(1)
	base := startServer(t, dagu, env)

	edit, err := json.Marshal(map[string]string{
		"spec":     strings.Replace(typo, "lod.sh", "load.sh", 1),
		"dagName":  "fix",
		"dagRunId": "fixed",
	})
	require.NoError(t, err)
	code, body := request(t, http.MethodPost, base+"/dag-runs/fix/typo/edit-retry", string(edit))
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"queued":true`)
	waitForRun(t, base+"/dag-runs/fix/fixed", "succeeded")
	dagu.ExpectFileContent("etl/out.txt", "loaded\n")
	dagu.ExpectFileContent("etl/child.txt", "loaded\n")
}

// startServer starts a server and a scheduler with env, and returns the base
// URL of the REST API once the server is healthy.
func startServer(t *testing.T, dagu *harness.Runner, env []string) string {
	t.Helper()
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	t.Cleanup(server.Stop)
	scheduler := dagu.StartWithEnv(append(slices.Clone(env), fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))),
		"scheduler")
	t.Cleanup(scheduler.Stop)
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	require.Eventually(t, func() bool {
		code, body := request(t, http.MethodGet, base+"/health", "")
		return code == http.StatusOK && strings.Contains(body, `"status":"healthy"`)
	}, harness.WaitTimeout(t), 50*time.Millisecond, server.Output())
	return base
}

// runDetails is the part of a run that the REST API gives, which the tests
// read.
type runDetails struct {
	StatusLabel string
	Error       string
	Nodes       []struct {
		StatusLabel string
		SubRuns     []struct{ DagRunID string }
	}
}

// waitForRun waits until the run at url has status, and returns it.
func waitForRun(t *testing.T, url, status string) runDetails {
	t.Helper()
	var run struct{ DagRunDetails runDetails }
	require.Eventually(t, func() bool {
		_, body := request(t, http.MethodGet, url, "")
		return json.Unmarshal([]byte(body), &run) == nil && run.DagRunDetails.StatusLabel == status
	}, harness.WaitTimeout(t), 50*time.Millisecond, url)
	return run.DagRunDetails
}

// request sends a request with a JSON body, when given, and returns the
// status code and the body of the answer, or 0 while the server does not
// accept connections.
func request(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

// homeEnv returns the environment of commands that share one Dagu home, and
// so see the runs of each other.
func homeEnv(t *testing.T) []string {
	t.Helper()
	return []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
}
