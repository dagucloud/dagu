// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runLockStale is when the run store of a DAG takes over a lock that a dead
// process left behind. A run process holds that lock while it writes its
// status, so a kill can leave it, and the restart of the DAG waits for it.
const runLockStale = 30 * time.Second

// serviceDAGYAML returns a DAG that the scheduler keeps alive. Each test uses
// its own DAG name because the socket of a run is named after its DAG.
func serviceDAGYAML(name, policy, script string) string {
	return fmt.Sprintf(`name: %s
restart_policy: %s
restart_wait_sec: 1
hist_retention_runs: 100
steps:
  - name: main
    run: |
%s
`, name, policy, indentQueueTestScript(script, 6))
}

// runs returns the runs of the fixture DAG, newest first.
func (f *fixture) runs() []ir.DAGRunStatus {
	f.t.Helper()
	runs, err := f.readRuns()
	require.NoError(f.t, err)
	return runs
}

func (f *fixture) readRuns() ([]ir.DAGRunStatus, error) {
	runs, err := f.th.DAGRunRepository.RecentStatuses(f.th.Context, f.dag.Name, 100)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(runs, func(a, b ir.DAGRunStatus) int {
		return cmp.Compare(b.CreatedAt, a.CreatedAt)
	})
	return runs, nil
}

// waitForRuns waits until the runs of the fixture DAG satisfy cond. The
// condition runs on another goroutine, where a failing require would only stop
// that goroutine, so a read error ends the wait and fails the test after it.
func (f *fixture) waitForRuns(label string, timeout time.Duration, cond func([]ir.DAGRunStatus) bool) []ir.DAGRunStatus {
	f.t.Helper()
	var (
		runs    []ir.DAGRunStatus
		readErr error
	)
	f.h.Wait.EventuallyEveryWithin(label, queueTestTimeout(timeout), 100*time.Millisecond, func() bool {
		runs, readErr = f.readRuns()
		return readErr != nil || cond(runs)
	})
	require.NoError(f.t, readErr)
	return runs
}

// restartDeclines counts the checks in which the restart scanner of the
// fixture's scheduler declined, for reason, to restart the fixture DAG. The
// scanner logs each of them.
func (f *fixture) restartDeclines(reason string) int {
	return f.logLines(`msg="Not restarting DAG"`, fmt.Sprintf(" dag=%s reason=%s", f.dag.Name, reason))
}

// waitForRestartDecline waits until the restart scanner has declined, for
// reason, to restart the fixture DAG in more than after checks. A test that
// expects no restart waits for that check instead of the time a restart takes.
func (f *fixture) waitForRestartDecline(reason string, after int, timeout time.Duration) {
	f.t.Helper()
	f.h.Wait.EventuallyEveryWithin("the restart scanner declining a restart: "+reason, queueTestTimeout(timeout), 100*time.Millisecond, func() bool {
		return f.restartDeclines(reason) > after
	})
}

// stepRunning reports whether the step of a run runs. Its process then takes
// a stop at once; before, it reads a stop from its attempt every few seconds.
func stepRunning(run ir.DAGRunStatus) bool {
	return run.Status == ir.Running && len(run.Nodes) == 1 && run.Nodes[0].Status == ir.NodeRunning
}

func countStatus(runs []ir.DAGRunStatus, status ir.Status) int {
	n := 0
	for _, run := range runs {
		if run.Status == status {
			n++
		}
	}
	return n
}

// Each run of a service DAG that ends, whether it succeeded or failed, is
// followed by a restart after restart_wait_sec. A DAG without restart_policy
// beside them gets no run.
func TestRestartPolicyRestartsEndedRuns(t *testing.T) {
	f := newFixture(t, serviceDAGYAML("restart-ended-succeeded", "always", "echo ok"))
	failing := f.addDAG(serviceDAGYAML("restart-ended-failed", "always", "exit 1"))
	plain := f.addDAG(`name: restart-plain
steps:
  - name: main
    run: echo ok
`)
	f.StartScheduler(60 * time.Second)
	defer f.Stop()

	for _, tt := range []struct {
		f      *fixture
		status ir.Status
	}{
		{f, ir.Succeeded},
		{failing, ir.Failed},
	} {
		runs := tt.f.waitForRuns("three ended runs of "+tt.f.dag.Name, 45*time.Second, func(runs []ir.DAGRunStatus) bool {
			return countStatus(runs, tt.status) >= 3
		})

		ended := slices.DeleteFunc(slices.Clone(runs), func(r ir.DAGRunStatus) bool {
			return r.Status != tt.status
		})
		for i := 0; i+1 < len(ended); i++ {
			next, previous := ended[i], ended[i+1]
			assert.Equal(t, ir.TriggerTypeRestart, next.TriggerType)
			started, err := time.Parse(time.RFC3339, next.StartedAt)
			require.NoError(t, err)
			finished, err := time.Parse(time.RFC3339, previous.FinishedAt)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, started.Sub(finished), time.Second,
				"run %s started before the restart wait after %s", next.DAGRunID, previous.DAGRunID)
		}
	}

	assert.Empty(t, plain.runs(), "a DAG without restart_policy is left alone")
}

// The restart scanner checks a DAG with an active run only when that run
// ends, so the run is started before the scheduler: its first check finds the
// run active, and the DAG restarts only once the run ends.
func TestRestartPolicyKeepsOneRun(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	f := newFixture(t, serviceDAGYAML("restart-one-run", "always", intgharness.PortableCommands().WaitForFile(release)))
	defer func() { _ = os.WriteFile(release, nil, 0600) }()

	runDone := make(chan error, 1)
	go func() {
		runDone <- f.th.ExecuteCommand(cmd.Start(), test.CmdTest{Args: []string{"start", f.dag.Location}})
	}()
	f.waitForRuns("a running run", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) == 1 && runs[0].Status == ir.Running
	})

	f.StartScheduler(60 * time.Second)
	defer f.Stop()
	f.waitForRestartDecline("run_active", 0, 20*time.Second)
	assert.Len(t, f.runs(), 1, "no run starts while one is running")

	require.NoError(t, os.WriteFile(release, nil, 0600))
	require.NoError(t, <-runDone)
	f.waitForRuns("a run after the first one ended", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) >= 2
	})
}

// An operator stop of a run is followed by a restart under always, and by
// none under unless-stopped.
func TestRestartPolicyStop(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	waitForRelease := intgharness.PortableCommands().WaitForFile(release)
	always := newFixture(t, serviceDAGYAML("restart-stop-always", "always", waitForRelease))
	unlessStopped := always.addDAG(serviceDAGYAML("restart-stop-unless-stopped", "unless-stopped", waitForRelease))
	always.StartScheduler(60 * time.Second)
	defer always.Stop()
	defer func() { _ = os.WriteFile(release, nil, 0600) }()

	for _, f := range []*fixture{always, unlessStopped} {
		f.waitForRuns("a running step of "+f.dag.Name, 20*time.Second, func(runs []ir.DAGRunStatus) bool {
			return len(runs) >= 1 && stepRunning(runs[0])
		})
		require.NoError(t, f.th.DAGRunMgr.Stop(f.th.Context, f.dag, ""))
	}
	for _, f := range []*fixture{always, unlessStopped} {
		f.waitForRuns("the stopped run of "+f.dag.Name, 20*time.Second, func(runs []ir.DAGRunStatus) bool {
			return countStatus(runs, ir.Aborted) == 1
		})
	}
	require.NoError(t, os.WriteFile(release, nil, 0600))

	always.waitForRuns("a run after the stop", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) >= 2 && runs[0].Status != ir.Aborted
	})
	unlessStopped.waitForRestartDecline("stopped", 0, 20*time.Second)
	runs := unlessStopped.runs()
	require.Len(t, runs, 1, "a stopped run is not restarted")
	assert.Equal(t, ir.Aborted, runs[0].Status)
}

// Two runs can overlap when the policy is added while they run. Stopping the
// newer one stops only that run, so the DAG restarts when the older one ends.
func TestRestartPolicyFollowsRunThatEndedLast(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	waitForRelease := intgharness.PortableCommands().WaitForFile(release)
	f := newFixture(t, serviceDAGYAML("restart-overlap", "no", waitForRelease))
	defer func() { _ = os.WriteFile(release, nil, 0600) }()

	const newerRun = "run-2"
	runsDone := make(chan error, 2)
	for i, runID := range []string{"run-1", newerRun} {
		go func() {
			runsDone <- f.th.ExecuteCommand(cmd.Start(), test.CmdTest{
				Args: []string{"start", "--run-id=" + runID, f.dag.Location},
			})
		}()
		f.waitForRuns("the newest step running", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
			return len(runs) == i+1 && stepRunning(runs[0])
		})
	}

	yaml := serviceDAGYAML("restart-overlap", "unless-stopped", waitForRelease)
	require.NoError(t, os.WriteFile(f.dag.Location, []byte(yaml), 0644))
	f.StartScheduler(60 * time.Second)
	defer f.Stop()

	require.NoError(t, f.th.DAGRunMgr.Stop(f.th.Context, f.dag, newerRun))
	f.waitForRuns("the stopped run", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Aborted) == 1
	})

	require.NoError(t, os.WriteFile(release, nil, 0600))
	<-runsDone
	<-runsDone
	runs := f.waitForRuns("a run after the older run ended", 30*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) >= 3
	})
	assert.Equal(t, ir.TriggerTypeRestart, runs[0].TriggerType)
}

// A queued restart can end without running. One dropped as aborted while its
// DAG is suspended, and one left queued without a queue item, as a crash
// between writing its status and queueing it leaves it, were not stopped by an
// operator: the DAG restarts once it is resumed, or once the lost run is
// failed as overdue. Dequeuing a restart counts as an operator stop: an always
// DAG goes on with a new run, and an unless-stopped DAG stays stopped.
func TestRestartPolicyQueuedRestartEnds(t *testing.T) {
	dropped := newFixture(t, serviceDAGYAML("restart-dropped", "unless-stopped", "echo ok"))
	lost := dropped.addDAG(serviceDAGYAML("restart-lost-queued", "always", "echo ok"))
	dequeuedAlways := dropped.addDAG(serviceDAGYAML("restart-dequeue-always", "always", "echo ok"))
	dequeuedUnlessStopped := dropped.addDAG(serviceDAGYAML("restart-dequeue-unless-stopped", "unless-stopped", "echo ok"))

	require.NoError(t, dropped.th.DAGRepository.SetSuspended(dropped.th.Context, dropped.dag.FileName(), true))
	droppedRun := dropped.enqueueByScheduler(ir.TriggerTypeRestart, time.Now())

	created := time.Now().Add(-time.Hour)
	lostRun := scheduler.GenerateRestartRunID(lost.dag.Name, "", time.Time{})
	attempt, err := lost.th.DAGRunRepository.CreateAttempt(lost.th.Context, lost.dag, created, lostRun, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(lost.th.Context))
	require.NoError(t, attempt.Write(lost.th.Context, ir.DAGRunStatus{
		Name:        lost.dag.Name,
		DAGRunID:    lostRun,
		AttemptID:   attempt.ID(),
		Status:      ir.Queued,
		TriggerType: ir.TriggerTypeRestart,
		CreatedAt:   created.UnixMilli(),
		QueuedAt:    stringutil.FormatTime(created),
	}))
	require.NoError(t, attempt.Close(lost.th.Context))

	dequeued := make(map[string]string)
	for _, f := range []*fixture{dequeuedAlways, dequeuedUnlessStopped} {
		runID := f.enqueueByScheduler(ir.TriggerTypeRestart, time.Now())
		f.th.RunCommand(t, cmd.Dequeue(), test.CmdTest{
			Args: []string{"dequeue", f.queue, "--dag-run", f.dag.Name + ":" + runID},
		})
		dequeued[f.dag.Name] = runID
	}

	dropped.StartScheduler(60 * time.Second)
	defer dropped.Stop()

	dropped.WaitForStatus(droppedRun, ir.Aborted, 20*time.Second)
	dropped.waitForRestartDecline("suspended", dropped.restartDeclines("suspended"), 20*time.Second)
	require.Len(t, dropped.runs(), 1, "a suspended DAG gets no new run")
	require.NoError(t, dropped.th.DAGRepository.SetSuspended(dropped.th.Context, dropped.dag.FileName(), false))

	lost.WaitForStatus(lostRun, ir.Failed, 20*time.Second)
	lost.waitForRuns("a run after the lost one", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Succeeded) >= 1
	})

	restarted := dequeuedAlways.waitForRuns("a run after the dequeued one", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Succeeded) >= 1
	})
	dequeuedUnlessStopped.waitForRestartDecline("stopped", 0, 20*time.Second)
	stopped := dequeuedUnlessStopped.runs()
	require.Len(t, stopped, 1, "a dequeued restart is not queued again")
	for _, runs := range [][]ir.DAGRunStatus{restarted, stopped} {
		oldest := runs[len(runs)-1]
		assert.Equal(t, dequeued[oldest.Name], oldest.DAGRunID)
		assert.Equal(t, ir.Aborted, oldest.Status, "the dequeued run stays in the history")
	}

	dropped.waitForRuns("a run after the DAG is resumed", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Succeeded) >= 1
	})
}

// A run aborted because a DAG-level precondition is not met was not stopped by
// an operator, so the DAG keeps checking its precondition.
func TestRestartPolicyRetriesUnmetPrecondition(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	condition := test.ForOS(
		"test -f "+test.PosixQuote(ready),
		"if (Test-Path "+test.PowerShellQuote(ready)+") { exit 0 } else { exit 1 }",
	)
	f := newFixture(t, fmt.Sprintf(`name: restart-precondition
restart_policy: unless-stopped
restart_wait_sec: 1
hist_retention_runs: 100
preconditions:
  - condition: %q
steps:
  - name: main
    run: echo ok
`, condition)).StartScheduler(60 * time.Second)
	defer f.Stop()

	f.waitForRuns("two runs aborted by the precondition", 30*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Aborted) >= 2
	})
	require.NoError(t, os.WriteFile(ready, nil, 0600))
	f.waitForRuns("a run once the precondition is met", 30*time.Second, func(runs []ir.DAGRunStatus) bool {
		return countStatus(runs, ir.Succeeded) >= 1
	})
}

// A run whose process is killed leaves a running status behind. The zombie
// detector marks it failed, and the DAG is then restarted, once and only after
// that: a stale status keeps the DAG busy until it is repaired. The kill comes
// once the step runs, after most of the status writes of the run's start. A
// kill during a write leaves the run lock behind, and the restart then waits
// for the lock to go stale.
func TestRestartPolicyRestartsAfterRunProcessIsKilled(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	f := newFixture(t,
		serviceDAGYAML("restart-killed", "unless-stopped", intgharness.PortableCommands().WaitForFile(release)),
		WithProcConfig(queueTestProcHeartbeatInterval, queueTestProcStaleThreshold),
		WithZombieConfig(50*time.Millisecond, 1),
	).StartScheduler(runLockStale + 90*time.Second)
	defer f.Stop()
	defer func() { _ = os.WriteFile(release, nil, 0600) }()

	runs := f.waitForRuns("a running step with a process", 20*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) >= 1 && stepRunning(runs[0]) && runs[0].PID > 0
	})
	killed := runs[0]

	process, err := os.FindProcess(int(killed.PID))
	require.NoError(t, err)
	require.NoError(t, process.Kill())

	runs = f.waitForRuns("the killed run repaired and a restart running", runLockStale+30*time.Second, func(runs []ir.DAGRunStatus) bool {
		return len(runs) >= 2 && runs[0].Status == ir.Running && runs[0].DAGRunID != killed.DAGRunID
	})
	assert.Equal(t, ir.TriggerTypeRestart, runs[0].TriggerType)

	var repaired *ir.DAGRunStatus
	for i := range runs {
		if runs[i].DAGRunID == killed.DAGRunID {
			repaired = &runs[i]
		}
	}
	require.NotNil(t, repaired)
	assert.Equal(t, ir.Failed, repaired.Status, "the killed run is marked failed, not left running")
	// The restart's ID follows from the run it replaces, and the scanner checks
	// the DAG again only when the restart ends.
	assert.Len(t, runs, 2, "one restart follows the killed run")
}
