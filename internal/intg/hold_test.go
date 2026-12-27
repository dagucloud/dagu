// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// setHold holds or releases a step of the run, or of a child run of it, and
// returns the reply.
func (r liveRun) setHold(t *testing.T, childRunID, step string, held bool, want int) string {
	t.Helper()
	run := r.url()
	if childRunID != "" {
		run += "/sub-dag-runs/" + childRunID
	}
	return r.server.Client().Put(run+"/steps/"+step+"/hold", api.SetStepHoldRequest{Hold: &held}).ExpectStatus(want).Send(t).Body
}

// awaitChild waits until step runs in the child run of call, and returns the ID
// of that run.
func (r liveRun) awaitChild(t *testing.T, call, step string) (childRunID string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, steps := r.read(t, "")
		if children := steps[call].SubRuns; children == nil || len(*children) == 0 {
			return false
		}
		childRunID = r.child(t, 0, call)
		_, steps = r.read(t, childRunID)
		return steps[step].Status == api.NodeStatus(ir.NodeRunning)
	}, 20*time.Second, 50*time.Millisecond)
	return childRunID
}

// A step on hold and the steps after it wait while other branches go on. A
// release before the run gets there leaves no trace. The run then waits without
// a process, more steps can be held, and each release continues it. The retry of
// an earlier step keeps the hold.
func TestHoldStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("go")
	run := startLiveRun(t, server, "hold-step", fmt.Sprintf(`type: graph
steps:
  - id: flaky
    run: test -f %[1]s/fixed
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: [build, flaky]
    run: echo deploy >> %[1]s/runs
  - id: verify
    depends: deploy
    run: echo verify >> %[1]s/runs
  - id: report
    depends: build
    run: echo report >> %[1]s/runs
`, test.PosixQuote(dir)))
	ran := func(want ...string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "runs"))
		require.NoError(t, err)
		require.ElementsMatch(t, want, strings.Fields(string(data)))
	}
	run.await(t, ir.NodeRunning, "build")
	run.await(t, ir.NodeFailed, "flaky")

	require.Contains(t, run.setHold(t, "", "build", true, http.StatusConflict), "cannot be held")
	for range 2 {
		run.setHold(t, "", "deploy", true, http.StatusOK)
	}
	touch("fixed")
	flaky := "flaky"
	server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{DagRunId: run.id, StepName: &flaky}).ExpectStatus(http.StatusOK).Send(t)
	run.await(t, ir.NodeSucceeded, "flaky")
	run.setHold(t, "", "report", true, http.StatusOK)
	run.setHold(t, "", "report", false, http.StatusOK)
	_, steps := run.read(t, "")
	require.Equal(t, api.NodeStatus(ir.NodeNotStarted), steps["deploy"].Status)
	require.NotNil(t, steps["deploy"].Hold)
	require.Nil(t, steps["report"].Hold)

	touch("go")
	run.awaitEnd(t, ir.Waiting)
	ran("report")
	_, steps = run.read(t, "")
	require.Equal(t, api.NodeStatus(ir.NodeOnHold), steps["deploy"].Status)
	require.NotNil(t, steps["deploy"].Hold)
	require.Equal(t, api.NodeStatus(ir.NodeNotStarted), steps["verify"].Status)
	refused := server.Client().Post(run.url()+"/steps/deploy/approve", api.ApproveStepRequest{}).ExpectStatus(http.StatusBadRequest).Send(t)
	require.Contains(t, refused.Body, "on_hold")

	run.setHold(t, "", "verify", true, http.StatusOK)
	run.setHold(t, "", "deploy", false, http.StatusOK)
	run.await(t, ir.NodeOnHold, "verify")
	run.awaitEnd(t, ir.Waiting)
	ran("report", "deploy")

	command := func(command *cobra.Command) error {
		return th.RunCommandWithError(t, command, test.CmdTest{Args: []string{command.Name(), "--run-id=" + run.id, "--step=verify", run.name}})
	}
	require.NoError(t, command(cmd.Hold()))
	require.NoError(t, command(cmd.Release()))
	run.awaitEnd(t, ir.Succeeded)
	ran("report", "deploy", "verify")
	_, steps = run.read(t, "")
	require.Nil(t, steps["verify"].Hold)
	require.Error(t, command(cmd.Hold()))
}

// A step of a child run is held by the ID of that run. The calling step then
// waits, the release continues both runs, and a stop ends both. The hold stays.
func TestHoldChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop_%t", stop), func(t *testing.T) {
			dir := t.TempDir()
			touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
			defer touch("go")
			name := fmt.Sprintf("hold-child-%t", stop)
			run := startLiveRun(t, server, name, fmt.Sprintf(`type: graph
steps:
  - id: call
    action: dag.run
    with:
      dag: %[2]s-leaf
  - id: after
    depends: call
    run: touch %[1]s/after
---
name: %[2]s-leaf
type: graph
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: build
    run: touch %[1]s/deployed
`, test.PosixQuote(dir), name))
			child := run.awaitChild(t, "call", "build")
			run.setHold(t, child, "deploy", true, http.StatusOK)
			touch("go")
			run.awaitEnd(t, ir.Waiting)
			_, steps := run.read(t, "")
			require.Equal(t, api.NodeStatus(ir.NodeWaiting), steps["call"].Status)
			require.Nil(t, steps["call"].Hold)
			require.NoFileExists(t, filepath.Join(dir, "deployed"))

			if stop {
				server.Client().Post(run.url()+"/stop", nil).ExpectStatus(http.StatusOK).Send(t)
				run.awaitEnd(t, ir.Aborted)
				ended, steps := run.read(t, child)
				require.Equal(t, api.Status(ir.Aborted), ended.Status)
				require.Equal(t, api.NodeStatus(ir.NodeAborted), steps["deploy"].Status)
				require.NotNil(t, steps["deploy"].Hold)
				require.NoFileExists(t, filepath.Join(dir, "deployed"))
				return
			}
			run.setHold(t, child, "deploy", false, http.StatusOK)
			run.awaitEnd(t, ir.Succeeded)
			require.FileExists(t, filepath.Join(dir, "deployed"))
			require.FileExists(t, filepath.Join(dir, "after"))
		})
	}
}

// While the root runs another step, the steps of a child run that waits are held and
// released too. A release continues the child run, and a hold leaves it waiting.
func TestHoldWaitingChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "long")
	defer dir.touch(t, "go")
	run := startLiveRun(t, server, "hold-waiting-child", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/long ]; do sleep 0.05; done
  - id: call
    action: dag.run
    with:
      dag: hold-waiting-leaf
  - id: after
    depends: call
    run: echo after >> %[1]s/runs
---
name: hold-waiting-leaf
type: graph
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: build
    run: echo deploy >> %[1]s/runs
  - id: verify
    depends: deploy
    run: echo verify >> %[1]s/runs
`, test.PosixQuote(string(dir))))
	child := run.awaitChild(t, "call", "build")
	run.setHold(t, child, "deploy", true, http.StatusOK)
	dir.touch(t, "go")
	run.await(t, ir.NodeWaiting, "call")

	run.setHold(t, child, "verify", true, http.StatusOK)
	require.Contains(t, run.setHold(t, child, "build", true, http.StatusConflict), "cannot be held")
	run.awaitIn(t, child, ir.NodeOnHold, "deploy")
	dir.requireRan(t)

	run.setHold(t, child, "deploy", false, http.StatusOK)
	run.awaitIn(t, child, ir.NodeOnHold, "verify")
	run.await(t, ir.NodeWaiting, "call")
	dir.requireRan(t, "deploy")

	th.RunCommand(t, cmd.Release(), test.CmdTest{Args: []string{"release", "--run-id=" + run.id, "--sub-run-id=" + child, "--step=verify", run.name}})
	run.await(t, ir.NodeSucceeded, "call", "after")
	run.await(t, ir.NodeRunning, "long")
	dir.requireRan(t, "deploy", "verify", "after")
}

// Only a person removes a hold. The automatic retry of a failed run stops at the
// held steps again, also in a child run that it continues.
func TestHoldOutlivesRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput(), test.WithConfigMutator(func(c *config.Config) {
		c.Scheduler.Port = 0
	}))
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("go")
	run := startLiveRun(t, server, "hold-retry", fmt.Sprintf(`type: graph
retry_policy:
  limit: 1
  interval_sec: 1
steps:
  - id: call
    action: dag.run
    with:
      dag: hold-retry-leaf
  - id: deploy
    depends: call
    run: touch %[1]s/deployed
---
name: hold-retry-leaf
type: graph
steps:
  - id: check
    run: |
      while [ ! -f %[1]s/go ]; do sleep 0.05; done
      test -f %[1]s/failed || { touch %[1]s/failed; exit 1; }
  - id: ship
    depends: check
    run: touch %[1]s/shipped
`, test.PosixQuote(dir)))
	child := run.awaitChild(t, "call", "check")
	run.setHold(t, "", "deploy", true, http.StatusOK)
	run.setHold(t, child, "ship", true, http.StatusOK)
	touch("go")
	run.awaitEnd(t, ir.Failed)

	// The scheduler queues the retry this way once the interval has passed.
	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ir.NewDAGRunRef(run.name, run.id))
	require.NoError(t, err)
	failed, err := attempt.ReadStatus(server.Context)
	require.NoError(t, err)
	queued, err := queue.EnqueueRetry(server.Context, server.DAGRunRepository, server.QueueStore, nil, failed, queue.EnqueueRetryOptions{AutoRetry: true})
	require.NoError(t, err)
	require.True(t, queued)
	ctx, stop := context.WithCancel(server.Context)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		th := test.Command{Helper: server.Helper}
		th.Context = ctx
		_ = th.ExecuteCommand(cmd.Scheduler(), test.CmdTest{
			Args: []string{"scheduler", "--dagu-home", filepath.Dir(server.Config.Paths.DAGsDir)},
		})
	}()
	defer func() {
		stop()
		<-stopped
	}()
	run.awaitEnd(t, ir.Waiting)
	require.NoFileExists(t, filepath.Join(dir, "shipped"))
	_, steps := run.read(t, child)
	require.Equal(t, api.NodeStatus(ir.NodeOnHold), steps["ship"].Status)
	require.NotNil(t, steps["ship"].Hold)

	run.setHold(t, child, "ship", false, http.StatusOK)
	run.await(t, ir.NodeOnHold, "deploy")
	run.awaitEnd(t, ir.Waiting)
	require.FileExists(t, filepath.Join(dir, "shipped"))
	require.NoFileExists(t, filepath.Join(dir, "deployed"))
	run.setHold(t, "", "deploy", false, http.StatusOK)
	run.awaitEnd(t, ir.Succeeded)
	require.FileExists(t, filepath.Join(dir, "deployed"))
}
