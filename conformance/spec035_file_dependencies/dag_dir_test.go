// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec035_file_dependencies_test

import (
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// dagDirDAG is a DAG that runs a script beside it through DAG_DIR, with the
// worker selector %s and the dependencies %s.
const dagDirDAG = `%s
steps:
  - id: load
    run: |
      test "$DAG_DIR" = "$DAG_RUN_WORK_DIR"
      sh "$DAG_DIR/scripts/load.sh"
%s
`

const (
	onWorker   = "worker_selector:\n  spec035: \"true\""
	withCopies = "    dependencies: [scripts]"
)

// With dependencies, DAG_DIR is the folder of the run, which has the copies.
func TestDAGDirWithDependencies(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	dagu.WriteFile("etl/etl.yaml", fmt.Sprintf(dagDirDAG, "", withCopies))

	dagu.Run("start", "etl/etl.yaml").ExpectExitCode(0)
}

// A worker does not have the folder of the DAG. With dependencies, the same
// DAG runs there. Without them, the run fails before its first step, and the
// error names dependencies, unless the run has a DAG_DIR of the user, here
// from a runtime profile.
func TestDAGDirOnWorker(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	startWorker(t, dagu, env)
	dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	dagu.WriteFile("etl/copies.yaml", fmt.Sprintf(dagDirDAG, onWorker, withCopies))
	dagu.WriteFile("etl/plain.yaml", fmt.Sprintf(dagDirDAG, onWorker, ""))
	dagu.WriteFile("etl/own.yaml", onWorker+"\nsteps:\n  - run: sh \"$DAG_DIR/scripts/load.sh\"\n")

	dagu.RunWithEnv(env, "start", "etl/copies.yaml").ExpectExitCode(0)
	plain := dagu.RunWithEnv(env, "start", "etl/plain.yaml")
	plain.ExpectExitCode(1)
	plain.ExpectStderrContains("the DAG uses DAG_DIR, but a worker does not have the folder of the DAG.\n" +
		"Name the files that the DAG needs, such as: dependencies: [scripts]")
	status := dagu.RunWithEnv(env, "status", "--format", "json", "etl/plain.yaml")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), `"status": "not_started"`)

	dagu.RunWithEnv(env, "profile", "create", "etl").ExpectExitCode(0)
	dagu.RunWithEnv(env, "profile", "set-var", "etl", "DAG_DIR", dagu.ProjectPath("etl")).ExpectExitCode(0)
	dagu.RunWithEnv(env, "start", "--profile=etl", "etl/own.yaml").ExpectExitCode(0)
}

// startWorker starts a coordinator and a worker with the label spec035=true
// in the Dagu home of env, which the end of the test stops.
func startWorker(t *testing.T, dagu *harness.Runner, env []string) {
	t.Helper()
	port := harness.FreePort(t)
	coordinator := dagu.StartWithEnv(env,
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	t.Cleanup(coordinator.Stop)
	address := fmt.Sprintf("127.0.0.1:%d", port)
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the coordinator does not listen")
	worker := dagu.StartWithEnv(env,
		"worker",
		"--worker.id=spec035-worker",
		"--worker.health-port=0",
		"--worker.labels=spec035=true",
		"--worker.coordinators="+address,
	)
	t.Cleanup(worker.Stop)
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
}
