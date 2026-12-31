// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestFirstStartMovesDefaultNamespaceState proves Spec 102 "First Start" and
// "What Moves" for an install without workspaces. A run finished on v2 and a
// run still running when the first start begins: a command refuses, changes
// nothing, and the run goes on. The first scheduler start cancels the live
// run and waits for its process to exit, then moves the default namespace's
// runs and logs into its state directory, where its commands read them as
// before.
func TestFirstStartMovesDefaultNamespaceState(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	v3 := []string{"DAGU_HOME=" + home}
	finished := writeDAGFile(t, filepath.Join(home, "dags", "finished.yaml"), "steps:\n  - id: greet\n    run: echo moved-with-its-run\n")
	live := writeDAGFile(t, filepath.Join(home, "dags", "live.yaml"), "steps:\n  - id: wait\n    run: sleep 120\n")

	v2 := newV2Install(t, home)
	v2.run(t, finished)
	running := v2.start(t, live)
	require.Eventually(t, func() bool {
		status, err := running.Status(t.Context())
		return err == nil && status.Status == "running"
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the run did not start")

	data := filepath.Join(home, "data")
	refused := dagu.RunWithEnv(v3, "history", "live")
	refused.ExpectExitCode(1)
	refused.ExpectStderrContains("The data in " + data + " still belongs to Dagu v2, which is active: live:" + running.ID() + ".\n" +
		"Wait until the run finishes, or start the Dagu server, which cancels active runs and updates the data.")
	for _, dir := range []string{"migration", "namespaces"} {
		require.NoDirExists(t, filepath.Join(data, dir))
	}
	current, err := running.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, "running", current.Status, "the command ended the run")

	dagu.StartWithEnv(append(v3, "DAGU_SCHEDULER_PORT=0"), "scheduler")
	// A command refuses until the scheduler holds the lock, and then waits
	// while the scheduler cancels the run and moves the data.
	require.Eventually(t, func() bool {
		return dagu.RunWithEnv(v3, "history", "live").ExitCode() == 0
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the scheduler did not migrate")

	history := dagu.RunWithEnv(v3, "history", "finished")
	history.ExpectExitCode(0)
	require.Contains(t, history.Stdout(), "Succeeded")
	// The run's process wrote its end in the run's record before the
	// record moved.
	history = dagu.RunWithEnv(v3, "history", "live")
	history.ExpectExitCode(0)
	require.Contains(t, history.Stdout(), "Aborted")

	status := dagu.RunWithEnv(v3, "status", "finished")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "moved-with-its-run")
	state := filepath.Join(home, "data", "namespaces", "default")
	require.Contains(t, status.Stdout(), filepath.Join(state, "logs", "finished"))
	for _, dir := range []string{"runs/finished", "runs/live", "logs/live"} {
		require.DirExists(t, filepath.Join(state, filepath.FromSlash(dir)))
	}
	for _, dir := range []string{"data/dag-runs", "logs/finished"} {
		require.NoDirExists(t, filepath.Join(home, filepath.FromSlash(dir)))
	}
}

// TestCommandInV2Run proves Spec 102 "First Start": a step of an active v2
// run that calls dagu does not cancel the run it belongs to. The command
// fails, and the run goes on to succeed.
func TestCommandInV2Run(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "dagu")
	stderr := filepath.Join(t.TempDir(), "history.err")
	// The step succeeds only when the command exits with 0 or 1. It runs
	// without a shell, whose syntax differs on Windows.
	dag := writeDAGFile(t, filepath.Join(home, "dags", "nested.yaml"), fmt.Sprintf(`env:
  - DAGU_HOME: %q
steps:
  - id: history
    action: exec
    with:
      command: %q
      args: [history, nested]
    stderr: %q
    continue_on:
      exit_code: [1]
      mark_success: true
`, home, harness.Binary(t), stderr))

	status, err := newV2Install(t, home).start(t, dag).Wait(t.Context())

	require.NoError(t, err)
	require.Equal(t, "succeeded", status.Status)
	output, err := os.ReadFile(stderr)
	require.NoError(t, err)
	require.Contains(t, string(output), "still belongs to Dagu v2, which is active: nested:")
}

// TestStatelessCommandsLeaveStateAlone proves Spec 102 "First Start": a
// command that reads no state neither migrates nor creates a namespace's
// state, so the first start that migrates finds nothing in its way.
func TestStatelessCommandsLeaveStateAlone(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "dagu")
	dagu := harness.NewRunner(t)
	for _, args := range [][]string{{"config"}, {"context", "list"}, {"namespace"}} {
		dagu.RunWithEnv([]string{"DAGU_HOME=" + home}, args...).ExpectExitCode(0)
	}

	for _, dir := range []string{"migration", "namespaces"} {
		require.NoDirExists(t, filepath.Join(home, "data", dir))
	}
}

// TestQuietFirstStart proves Spec 102 "First Start": on a new install, the
// first command migrates without logging, so its stderr holds nothing of
// the migration.
func TestQuietFirstStart(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "dagu")
	dag := writeDAGFile(t, filepath.Join(t.TempDir(), "greet.yaml"), "steps:\n  - id: greet\n    run: echo hello\n")
	result := harness.NewRunner(t).RunWithEnv([]string{"DAGU_HOME=" + home}, "validate", dag)
	result.ExpectExitCode(0)
	result.ExpectStderr("")
	require.DirExists(t, filepath.Join(home, "data", "migration"), "the command did not migrate")
}

func writeDAGFile(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}
