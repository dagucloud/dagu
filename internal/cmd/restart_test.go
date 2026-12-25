// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestRestartCommand(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	release := newHoldFile(t)
	dag := th.DAG(t, fmt.Sprintf(`params: "p1"
steps:
  - name: "1"
    run: "echo $1"
  - name: "2"
    run: %q
`, holdUntilFileExistsCommand(release)))

	// Start the DAG to restart.
	done1 := make(chan struct{})
	go func() {
		args := []string{"start", `--params="foo"`, dag.Location}
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: args})
		close(done1)
	}()

	// Wait for the DAG to be running.
	dag.AssertCurrentStatus(t, ir.Running)

	// Restart the DAG.
	done2 := make(chan struct{})
	go func() {
		args := []string{"restart", "--schedule-time=2026-03-13T10:00:00Z", dag.Location}
		th.RunCommand(t, cmd.Restart(), test.CmdTest{Args: args})
		close(done2)
	}()
	releaseDone := releaseHoldFileWhenRecentStatusCountAtLeast(t, th, dag.Name, 2, release)

	// Wait for both executions to complete.
	require.NoError(t, <-releaseDone)
	<-done1
	<-done2

	// Check parameter was the same as the first execution
	loaded, err := spec.Load(th.Context, dag.Location, spec.WithBaseConfig(th.Config.Paths.BaseConfig))
	require.NoError(t, err)

	// Check parameter was the same as the first execution
	recentHistory, err := th.DAGRunRepository.RecentStatuses(th.Context, loaded.Name, 2)
	require.NoError(t, err)

	require.Len(t, recentHistory, 2)
	require.Equal(t, recentHistory[0].Params, recentHistory[1].Params)
	require.Equal(t, "2026-03-13T10:00:00Z", recentHistory[0].ScheduleTime)
}

// A slot named with --scheduled-at makes the restarted run manual, so the
// scheduler reads it by when it ran, not as its own run of the slot.
func TestRestartCommand_ScheduledAtRunIsManual(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	release := newHoldFile(t)
	dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: hold
    run: %q
`, holdUntilFileExistsCommand(release)))

	done1 := make(chan struct{})
	go func() {
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
		close(done1)
	}()
	dag.AssertCurrentStatus(t, ir.Running)

	done2 := make(chan struct{})
	go func() {
		args := []string{"restart", "--scheduled-at=2026-03-13T10:00:00Z", dag.Location}
		th.RunCommand(t, cmd.Restart(), test.CmdTest{Args: args})
		close(done2)
	}()
	releaseDone := releaseHoldFileWhenRecentStatusCountAtLeast(t, th, dag.Name, 2, release)
	require.NoError(t, <-releaseDone)
	<-done1
	<-done2

	recentHistory, err := th.DAGRunRepository.RecentStatuses(th.Context, dag.Name, 1)
	require.NoError(t, err)
	require.Len(t, recentHistory, 1)
	require.Equal(t, ir.TriggerTypeManual, recentHistory[0].TriggerType)
	scheduledAt, err := time.Parse(time.RFC3339, recentHistory[0].ScheduleTime)
	require.NoError(t, err)
	require.True(t, scheduledAt.Equal(time.Date(2026, 3, 13, 10, 0, 0, 0, time.UTC)))
}

// The scheduler starts the runs of a DAG with a restart_policy, so the restart
// command, which starts a run of its own, is refused.
func TestRestartCommand_RejectsServiceDAG(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `restart_policy: always
restart_wait_sec: 1
steps:
  - name: "1"
    run: "echo ok"
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})

	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, `sets restart_policy "always"`)
}

// A DAG with a restart_policy that has no run yet is refused for its policy,
// not for its missing history.
func TestRestartCommand_RejectsServiceDAGWithoutRun(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `restart_policy: always
restart_wait_sec: 1
steps:
  - name: "1"
    run: "echo ok"
`)

	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, `sets restart_policy "always"`)
}

// A DAG disabled while a run is alive refuses a restart, which would start
// a new run, and that run is left alone. The file the run came from decides,
// though the command names the DAG, which its file names otherwise.
func TestRestartCommand_RejectsDisabledDAG(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	release := newHoldFile(t)
	steps := fmt.Sprintf("name: restart_renamed\nsteps:\n  - name: \"1\"\n    run: %q\n", holdUntilFileExistsCommand(release))
	dag := th.DAG(t, steps)

	done := make(chan struct{})
	go func() {
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
		close(done)
	}()
	dag.AssertCurrentStatus(t, ir.Running)

	require.NoError(t, os.WriteFile(dag.Location, []byte("disabled: true\n"+steps), 0o600))
	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Name}})
	require.ErrorIs(t, err, ir.ErrDAGDisabled)
	dag.AssertCurrentStatus(t, ir.Running)

	releaseHoldFile(t, release)
	<-done
}

// The scheduler reads the current definition of a DAG, so a restart_policy
// added while a run is alive already refuses the command, and that run is left
// alone.
func TestRestartCommand_RejectsPolicyAddedWhileRunning(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	release := newHoldFile(t)
	steps := fmt.Sprintf("steps:\n  - name: \"1\"\n    run: %q\n", holdUntilFileExistsCommand(release))
	dag := th.DAG(t, steps)

	done := make(chan struct{})
	go func() {
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
		close(done)
	}()
	dag.AssertCurrentStatus(t, ir.Running)

	require.NoError(t, os.WriteFile(dag.Location, []byte("restart_policy: always\nrestart_wait_sec: 1\n"+steps), 0o600))
	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, `sets restart_policy "always"`)
	dag.AssertCurrentStatus(t, ir.Running)

	releaseHoldFile(t, release)
	<-done
}

// A run that is not running cannot be restarted, so the command says so even
// when the DAG saved with the run cannot be read.
func TestRestartCommand_NotRunningWithoutSnapshot(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `steps:
  - name: "1"
    run: "echo ok"
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})

	snapshots, err := filepath.Glob(filepath.Join(th.NamespacePaths.DAGRunsDir, "*", "dag-runs", "*", "*", "*", "*", "*", "dag.json"))
	require.NoError(t, err)
	require.Len(t, snapshots, 1)
	require.NoError(t, os.Remove(snapshots[0]))

	err = th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, "is not running")
}

// A DAG file that is gone still names its runs, so restart given its path
// reaches the run and its snapshot.
func TestRestartCommand_DefinitionGone(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `steps:
  - name: "1"
    run: "echo ok"
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	require.NoError(t, os.Remove(dag.Location))

	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, "is not running")
}

// With a run key, a restarted run reports its trigger: manual for a slot
// named with --scheduled-at, which dagu start would leave out. Not parallel:
// the run key comes from the environment.
func TestRestartCommand_JobRunTrigger(t *testing.T) {
	console := newJobConsole(t)
	th := test.SetupCommand(t)
	release := newHoldFile(t)
	dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: hold
    run: %q
`, holdUntilFileExistsCommand(release)))

	done1 := make(chan struct{})
	go func() {
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
		close(done1)
	}()
	dag.AssertCurrentStatus(t, ir.Running)

	done2 := make(chan struct{})
	go func() {
		args := []string{"restart", "--scheduled-at=2026-03-13T10:00:00Z", dag.Location}
		th.RunCommand(t, cmd.Restart(), test.CmdTest{Args: args})
		close(done2)
	}()
	releaseDone := releaseHoldFileWhenRecentStatusCountAtLeast(t, th, dag.Name, 2, release)
	require.NoError(t, <-releaseDone)
	<-done1
	<-done2

	restarted, err := th.DAGRunRepository.RecentStatuses(th.Context, dag.Name, 1)
	require.NoError(t, err)
	require.Len(t, restarted, 1)
	console.requireAttemptReported(t, restarted[0].AttemptID, "manual")
}

func TestRestartCommand_BuiltExecutableRestoresExplicitEnv(t *testing.T) {
	th := test.SetupCommand(t, test.WithBuiltExecutable())
	t.Setenv("CMD_RESTART_EXPLICIT_ENV", "from-host")

	holdTimeout := builtExecutableRestartWaitTimeout(t)
	release := newHoldFile(t)
	dag := th.DAG(t, fmt.Sprintf(`name: built-restart-explicit-env
env:
  - EXPORTED_SECRET: ${CMD_RESTART_EXPLICIT_ENV}
steps:
  - name: "hold"
    run: %q
  - name: "capture"
    run: printf '%%s|%%s' "$EXPORTED_SECRET" "${CMD_RESTART_EXPLICIT_ENV:-}"
    output: RESULT
`, holdUntilFileExistsCommandWithin(release, holdTimeout)))

	startDone := make(chan error, 1)
	go func() {
		startDone <- th.ExecuteCommand(cmd.Start(), test.CmdTest{
			Args: []string{"start", dag.Location},
		})
	}()

	require.Eventually(t, func() bool {
		status, err := th.DAGRunMgr.GetCurrentStatus(th.Context, dag.DAG, "")
		return err == nil && status != nil && status.Status == ir.Running
	}, 10*time.Second, 100*time.Millisecond)

	releaseDone := releaseHoldFileWhenRecentStatusCountAtLeastWithin(t, th, dag.Name, 2, release, holdTimeout)
	test.RunBuiltCLI(t, th.Helper, []string{"CMD_RESTART_EXPLICIT_ENV=from-host"}, "restart", dag.Name)
	require.NoError(t, <-releaseDone)

	require.NoError(t, <-startDone)

	latestStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, latestStatus.Status)
	require.Equal(t, "from-host|", test.StatusOutputValue(t, &latestStatus, "RESULT"))

	latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, latestStatus.DAGRunID))
	require.NoError(t, err)
	latestAttemptStatus, err := latestAttempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, "from-host|", test.StatusOutputValue(t, latestAttemptStatus, "RESULT"))
}

func builtExecutableRestartWaitTimeout(t *testing.T) time.Duration {
	t.Helper()

	return boundedWaitTimeout(t, 6*commandLogWaitTimeout())
}
