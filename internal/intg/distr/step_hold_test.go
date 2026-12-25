// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run on a worker takes a hold and a release while a step of it runs. It waits at
// the held step without a process, and the release continues it on a worker.
func TestHoldStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
	defer touch("go")
	f := newTestFixture(t, fmt.Sprintf(`
type: graph
worker_selector:
  type: test-worker
steps:
  - id: build
    run: touch %[1]s/started; while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: deploy
    depends: build
    run: echo deploy >> %[1]s/runs
  - id: report
    depends: build
    run: echo report >> %[1]s/runs
`, test.PosixQuote(dir)), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled())
	defer f.cleanup()
	ran := func() []string {
		data, err := os.ReadFile(filepath.Join(dir, "runs"))
		require.NoError(t, err)
		return strings.Fields(string(data))
	}

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(60 * time.Second)
	run := f.waitForStatus(ir.Running, 20*time.Second)
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err == nil
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
	command := func(command *cobra.Command, step string) {
		t.Helper()
		root := &cobra.Command{Use: "root"}
		root.AddCommand(command)
		root.SetArgs(test.WithConfigFlag([]string{command.Name(), "--run-id=" + run.DAGRunID, "--step=" + step, run.Name}, f.coord.Config))
		require.NoError(t, root.ExecuteContext(f.coord.Context))
	}

	command(cmd.Hold(), "deploy")
	command(cmd.Hold(), "report")
	command(cmd.Release(), "report")
	stored, err := f.latestStoredStatus()
	require.NoError(t, err)
	require.Equal(t, ir.Running, stored.Status)
	require.NotNil(t, stored.Nodes[1].Hold)
	require.Nil(t, stored.Nodes[2].Hold)

	touch("go")
	waiting := f.waitForStatus(ir.Waiting, 20*time.Second)
	require.Equal(t, ir.NodeOnHold, waiting.Nodes[1].Status)
	require.Equal(t, []string{"report"}, ran())

	command(cmd.Release(), "deploy")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
	require.Nil(t, ended.Nodes[1].Hold)
	require.Equal(t, []string{"report", "deploy"}, ran())
}

// A run on a worker takes a retry of a failed step, a push back, a completed human
// task, a chat message, and the end of a chat while a step of it runs. The steps that
// these let start run beside that one, and the log of the retried step keeps both
// executions. The retry and the push back of a call step each give its child run a new
// attempt.
func TestChangeStepsOfRunningRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600)) }
	defer touch("go")
	f := newTestFixture(t, fmt.Sprintf(`
type: graph
worker_selector:
  type: test-worker
env:
  - PATH=%[2]s:${PATH}
  - CLAUDE_CONFIG_DIR=%[3]s
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: migrate
    run: echo migrate; test -f %[1]s/fixed
  - id: notify
    depends: migrate
    run: touch %[1]s/notified
  - id: call
    action: dag.run
    with:
      dag: child
  - id: review
    depends: call
    action: human.task
    with:
      prompt: Review the change
      push_back:
        rewind_to: call
  - id: publish
    depends: review
    run: touch %[1]s/published
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
  - id: deploy
    depends: plan
    run: touch %[1]s/deployed
---
name: child
steps:
  - id: test
    run: test -f %[1]s/fixed
`, test.PosixQuote(dir), buildFakeClaude(t), t.TempDir()), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled(), withLogPersistence())
	defer f.cleanup()

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(60 * time.Second)
	run := f.waitForStatus(ir.Running, 20*time.Second)
	// waitForSteps returns the running run once its steps have these statuses.
	waitForSteps := func(want map[string]ir.NodeStatus) (stored ir.DAGRunStatus) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			var err error
			stored, err = f.latestStoredStatus()
			require.NoError(c, err)
			require.Equal(c, ir.Running, stored.Status)
			for step, status := range want {
				node, err := stored.NodeByName(step)
				require.NoError(c, err)
				require.Equal(c, status, node.Status, step)
			}
		}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
		return stored
	}
	// attemptOfChild returns the attempt of the child run that ended with status.
	attemptOfChild := func(stored ir.DAGRunStatus, status ir.Status) string {
		t.Helper()
		child := readDistributedSubAttemptStatus(t, f, run.DAGRun(), requireNodeByID(t, stored, "call").SubRuns[0].DAGRunID)
		require.Equal(t, status, child.Status)
		return child.AttemptID
	}
	stored := waitForSteps(map[string]ir.NodeStatus{"migrate": ir.NodeFailed, "call": ir.NodeFailed, "plan": ir.NodeWaiting})
	failed := attemptOfChild(stored, ir.Failed)

	touch("fixed")
	for _, step := range []string{"migrate", "call"} {
		root := &cobra.Command{Use: "root"}
		root.AddCommand(cmd.Retry())
		root.SetArgs(test.WithConfigFlag([]string{"retry", "--run-id=" + run.DAGRunID, "--step=" + step, run.Name}, f.coord.Config))
		require.NoError(t, root.ExecuteContext(f.coord.Context))
	}
	retried := attemptOfChild(waitForSteps(map[string]ir.NodeStatus{"review": ir.NodeWaiting}), ir.Succeeded)
	require.NotEqual(t, failed, retried)
	f.runHumanTaskCommand("push-back", "--run-id="+run.DAGRunID, "--step=review")
	require.Eventually(t, func() bool {
		stored, err := f.latestStoredStatus()
		require.NoError(t, err)
		review := requireNodeByID(t, stored, "review")
		return review.Status == ir.NodeWaiting && review.ApprovalIteration == 1
	}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
	require.NotEqual(t, retried, attemptOfChild(stored, ir.Succeeded))
	f.runHumanTaskCommand("complete", "--run-id="+run.DAGRunID, "--step=review")
	f.runChatCommand("send", run.DAGRunID, "Ship it.")
	stored = waitForSteps(map[string]ir.NodeStatus{
		"notify": ir.NodeSucceeded, "publish": ir.NodeSucceeded, "plan": ir.NodeWaiting,
	})
	migrate, err := stored.NodeByName("migrate")
	require.NoError(t, err)
	log, err := os.ReadFile(migrate.Stdout)
	require.NoError(t, err)
	require.Equal(t, "migrate\nmigrate\n", string(log))
	require.Contains(t, f.runChatCommand("show", run.DAGRunID), `"result":"reply 2"`)
	f.runChatCommand("end", run.DAGRunID)
	waitForSteps(map[string]ir.NodeStatus{"deploy": ir.NodeSucceeded})

	touch("go")
	ended := f.waitForStatus(ir.Succeeded, 20*time.Second)
	f.assertWorkerID(ended, "worker-1")
	require.Equal(t, run.AttemptID, ended.AttemptID)
	require.Len(t, ended.Answers, 6)
}
