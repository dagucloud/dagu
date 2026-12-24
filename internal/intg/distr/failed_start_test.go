// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
)

// A retry that a worker cannot start ran nothing. The run keeps its steps and
// its slot, retry_policy retries it up to its limit, and the retry that starts
// runs only the steps that are left.
func TestRetry_FailsToStartOnWorker(t *testing.T) {
	parallelUnlessWindows(t)

	const slot = "2026-12-24T00:00:00Z"
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	for name, tc := range map[string]struct {
		breakTask func(definition string) string
		wantErr   string
	}{
		"Load": {
			breakTask: func(string) string { return "steps: [" },
			wantErr:   "failed to load DAG",
		},
		"Setup": {
			breakTask: func(definition string) string {
				return definition + fmt.Sprintf(`
tools:
  registry: {type: local, path: %q}
  packages:
    - {package: example/tool, version: v1.0.0, commands: [tool]}
`, missing)
			},
			wantErr: "prepare DAG tools",
		},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			ran := filepath.Join(t.TempDir(), "ran")
			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
retry_policy:
  limit: 1
  interval_sec: 1
steps:
  - id: first
    run: echo ran >> %q
  - id: second
    run: exit 1
    depends: first
`, ran), withWorkerCount(0), withCoordinatorEnabled())
			defer f.cleanup()

			var broken, fixed atomic.Bool
			f.workers = append(f.workers, f.setupWorkerWithAfterAckHook("worker-1", map[string]string{"test": "true"}, "",
				func(_ context.Context, task *coordinatorv1.Task) bool {
					if broken.Load() {
						task.Definition = tc.breakTask(task.Definition)
					}
					if fixed.Load() {
						task.Definition = strings.Replace(task.Definition, "exit 1", "exit 0", 1)
					}
					return false
				}))
			requireKept := func(status ir.DAGRunStatus, autoRetries int) {
				t.Helper()
				require.Equal(t, ir.Failed, status.Status)
				require.Contains(t, status.Error, tc.wantErr)
				require.Len(t, status.Nodes, 2)
				require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status)
				require.Equal(t, ir.NodeFailed, status.Nodes[1].Status)
				require.Equal(t, slot, status.ScheduleTime)
				require.Equal(t, autoRetries, status.AutoRetryCount)
			}

			commands := launcher.NewSubCmdBuilder(f.coord.Config)
			require.Error(t, f.runCommand(asUser(commands.Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true, ScheduleTime: slot}))))
			started := f.requireRanOn(ir.Failed, "worker-1")
			retry := asUser(commands.Retry(f.dagWrapper.DAG, launcher.RetryOptions{DAGRunID: started.DAGRunID}))

			broken.Store(true)
			require.Error(t, f.runCommand(retry))
			requireKept(f.requireRanOn(ir.Failed, "worker-1"), 0)

			// The scanner reads the runs once as the scheduler starts.
			f.startSchedulerWithClock(30*time.Second, func() time.Time { return time.Now().Add(time.Minute) })
			var retried ir.DAGRunStatus
			f.requireEventuallyNoSchedulerError("the failed retry should be retried", 25*time.Second, 100*time.Millisecond, func() bool {
				var err error
				retried, err = f.latestStoredStatus()
				return err == nil && retried.Status == ir.Failed && retried.AutoRetryCount > 0
			})
			requireKept(retried, retried.AutoRetryLimit)

			broken.Store(false)
			fixed.Store(true)
			require.NoError(t, f.runCommand(retry))
			f.assertAllNodesSucceeded(f.requireRanOn(ir.Succeeded, "worker-1"))
			output, err := os.ReadFile(ran)
			require.NoError(t, err)
			require.Equal(t, 1, strings.Count(string(output), "ran"), "runs of the first step")
		})
	}
}

// A step retry of a run that succeeded, which a worker cannot start, still owes
// its steps. The run does not succeed until they ran, here in the automatic
// retry.
func TestRetryStep_FailsToStartOnWorker(t *testing.T) {
	parallelUnlessWindows(t)

	for name, downstream := range map[string]bool{"Step": false, "Downstream": true} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			ran := filepath.Join(t.TempDir(), "ran")
			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
retry_policy:
  limit: 1
  interval_sec: 1
env:
  - RAN: %q
steps:
  - id: build
    run: echo build >> "$RAN"
  - id: deploy
    run: echo deploy >> "$RAN"
    depends: build
  - id: notify
    run: echo notify >> "$RAN"
    depends: deploy
`, ran), withWorkerCount(0), withCoordinatorEnabled())
			defer f.cleanup()

			var broken atomic.Bool
			f.workers = append(f.workers, f.setupWorkerWithAfterAckHook("worker-1", map[string]string{"test": "true"}, "",
				func(_ context.Context, task *coordinatorv1.Task) bool {
					if broken.Load() {
						task.Definition = "steps: ["
					}
					return false
				}))

			commands := launcher.NewSubCmdBuilder(f.coord.Config)
			require.NoError(t, f.runCommand(asUser(commands.Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true}))))
			started := f.requireRanOn(ir.Succeeded, "worker-1")

			broken.Store(true)
			require.Error(t, f.runCommand(asUser(commands.Retry(f.dagWrapper.DAG, launcher.RetryOptions{
				DAGRunID: started.DAGRunID, Step: "deploy", IncludeDownstream: downstream,
			}))))
			failed := f.requireRanOn(ir.Failed, "worker-1")
			require.Len(t, failed.Nodes, 3)
			require.Equal(t, ir.NodeSucceeded, failed.Nodes[0].Status)
			require.Equal(t, ir.NodeFailed, failed.Nodes[1].Status)
			wantNotify := ir.NodeSucceeded
			if downstream {
				wantNotify = ir.NodeFailed
			}
			require.Equal(t, wantNotify, failed.Nodes[2].Status)

			broken.Store(false)
			// The scanner reads the runs once as the scheduler starts.
			f.startSchedulerWithClock(30*time.Second, func() time.Time { return time.Now().Add(time.Minute) })
			f.requireEventuallyNoSchedulerError("the run should be retried", 25*time.Second, 100*time.Millisecond, func() bool {
				status, err := f.latestStoredStatus()
				return err == nil && status.Status == ir.Succeeded
			})
			output, err := os.ReadFile(ran)
			require.NoError(t, err)
			require.Equal(t, []string{"build", "deploy", "notify", "deploy", "notify"}, strings.Fields(string(output)))
		})
	}
}

// A retry of a child run's step that a worker cannot start keeps the child, so
// the same request runs that step again.
func TestRetryChildStep_FailsToStartOnWorker(t *testing.T) {
	parallelUnlessWindows(t)

	ran := filepath.Join(t.TempDir(), "ran")
	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
env:
  - RAN: %[1]q
steps:
  - id: call
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - id: build
    run: echo build >> %[1]q
  - id: ship
    run: echo ship >> %[1]q
    depends: build
`, ran), withWorkerCount(0), withCoordinatorEnabled())
	defer f.cleanup()

	var broken atomic.Bool
	f.workers = append(f.workers, f.setupWorkerWithAfterAckHook("worker-1", map[string]string{"test": "true"}, "",
		func(_ context.Context, task *coordinatorv1.Task) bool {
			if broken.Load() {
				task.Definition = "steps: ["
			}
			return false
		}))

	commands := launcher.NewSubCmdBuilder(f.coord.Config)
	require.NoError(t, f.runCommand(asUser(commands.Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true}))))
	started := f.requireRanOn(ir.Succeeded, "worker-1")
	require.Len(t, started.Nodes, 1)
	require.Len(t, started.Nodes[0].SubRuns, 1)
	child := started.Nodes[0].SubRuns[0].DAGRunID
	retryShip := func() error {
		path, _, err := f.coord.DAGRunRepository.ResolveRetryPath(f.coord.Context, started.DAGRun(), child, "ship")
		require.NoError(t, err)
		return f.runCommand(asUser(commands.Retry(f.dagWrapper.DAG, launcher.RetryOptions{
			DAGRunID: started.DAGRunID, Step: path.RootStep(), RetryPath: path,
		})))
	}

	broken.Store(true)
	require.Error(t, retryShip())
	failed := f.requireRanOn(ir.Failed, "worker-1")
	require.Equal(t, ir.NodeFailed, failed.Nodes[0].Status)

	broken.Store(false)
	require.NoError(t, retryShip())
	retried := f.requireRanOn(ir.Succeeded, "worker-1")
	require.Len(t, retried.Nodes[0].SubRuns, 1)
	require.Equal(t, child, retried.Nodes[0].SubRuns[0].DAGRunID)
	output, err := os.ReadFile(ran)
	require.NoError(t, err)
	require.Equal(t, []string{"build", "ship", "ship"}, strings.Fields(string(output)))
}
