// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGlobalConcurrency(t *testing.T) {
	startedDir := t.TempDir()
	releaseFile := filepath.Join(t.TempDir(), "release")
	maxDiff := 2 * time.Second
	switch {
	case runtime.GOOS == "windows" && raceEnabled():
		maxDiff = 10 * time.Second
	case runtime.GOOS == "windows":
		// StartedAt is second-granularity in persisted queue statuses, so give
		// Windows enough overlap budget to avoid false negatives from rounding.
		maxDiff = 5 * time.Second
	}

	f := newFixture(t, fmt.Sprintf(`
name: sleep-dag
queue: global-queue
steps:
  - name: sleep
    run: |
%s
`, indentQueueTestScript(markQueueRunStartedAndWaitCommand(startedDir, releaseFile), 6)), WithQueue("global-queue"), WithGlobalQueue("global-queue", 3), WithoutParallelTests()).
		Enqueue(3).StartScheduler(30 * time.Second)
	released := false
	stopped := false
	defer func() {
		if !released {
			_ = os.WriteFile(releaseFile, []byte("release"), 0600)
		}
		if !stopped {
			f.Stop()
		}
	}()

	f.WaitDrain(35 * time.Second)
	f.WaitForStartedFiles(startedDir, 3, 20*time.Second)
	f.AssertConcurrent(maxDiff)

	require.NoError(t, os.WriteFile(releaseFile, []byte("release"), 0600))
	released = true
	f.WaitForAllStatuses(ir.Succeeded, 20*time.Second)
	f.WaitForAllStopped(10 * time.Second)
	f.Stop()
	stopped = true
}

func markQueueRunStartedAndWaitCommand(startedDir, releaseFile string) string {
	waitForRelease := intgharness.PortableCommands().WaitForFile(releaseFile)
	return test.ForOS(
		fmt.Sprintf(`mkdir -p %s
run_id=$(printenv DAG_RUN_ID 2>/dev/null || true)
if [ -z "$run_id" ]; then
  run_id=$$
fi
: > %s/"started-$run_id"
%s`, test.PosixQuote(startedDir), test.PosixQuote(startedDir), waitForRelease),
		fmt.Sprintf(`New-Item -ItemType Directory -Path %s -Force | Out-Null
$runId = $env:DAG_RUN_ID
if ([string]::IsNullOrWhiteSpace($runId)) {
  $runId = [guid]::NewGuid().ToString()
}
New-Item -ItemType File -Path (Join-Path %s ("started-" + $runId)) -Force | Out-Null
%s`, test.PowerShellQuote(startedDir), test.PowerShellQuote(startedDir), waitForRelease),
	)
}

func indentQueueTestScript(script string, spaces int) string {
	indent := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimRight(script, "\n"), "\n")
	for i, line := range lines {
		lines[i] = indent + line
	}
	return strings.Join(lines, "\n")
}

func TestLocalQueueFIFOProcessing(t *testing.T) {
	f := newFixture(t, fmt.Sprintf(`
name: batch-dag
max_active_runs: 3
steps:
  - name: sleep
    run: %s
`, test.ShellQuote(test.Sleep(time.Second)))).Enqueue(2).StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitDrain(20 * time.Second)
	times := f.collectStartTimes()
	require.Len(t, times, 2)
	for i := 1; i < len(times); i++ {
		diff := times[i].Sub(times[i-1])
		require.GreaterOrEqual(t, diff, 900*time.Millisecond,
			"Local queue should process sequentially (FIFO), not concurrently")
	}
}

// A queued run of high priority starts before an older one of low priority,
// and every queued run of the DAG succeeds and leaves the queue.
func TestPriorityOrdering(t *testing.T) {
	f := newFixture(t, `
name: priority-dag
max_active_runs: 1
steps:
  - name: echo
    run: echo done
`).
		EnqueueWithPriority(queue.QueuePriorityLow).
		EnqueueWithPriority(queue.QueuePriorityHigh).
		StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitForAllStatusesAndDrain(ir.Succeeded, 20*time.Second, 35*time.Second)

	times := f.collectStartTimes()
	require.Len(t, times, 2)
	lowPriorityStart, highPriorityStart := times[0], times[1]
	require.True(t, highPriorityStart.Before(lowPriorityStart) || highPriorityStart.Equal(lowPriorityStart),
		"High priority runs should start before or equal to low priority runs")
}

func TestRetryEnqueue(t *testing.T) {
	f := newFixture(t, `
name: retry-dag
queue: retry-queue
steps:
  - name: echo
    run: echo retried
`, WithQueue("retry-queue"), WithGlobalQueue("retry-queue", 1)).
		FailedRun()

	runID := f.runIDs[0]

	ref := ir.NewDAGRunRef(f.dag.Name, runID)
	att, err := f.th.DAGRunRepository.FindAttempt(f.th.Context, ref)
	require.NoError(t, err)
	status, err := att.ReadStatus(f.th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, status.Status)

	f.RetryEnqueue(runID)

	att, err = f.th.DAGRunRepository.FindAttempt(f.th.Context, ref)
	require.NoError(t, err)
	status, err = att.ReadStatus(f.th.Context)
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, status.Status)
	assert.NotEmpty(t, status.QueuedAt)
	assert.Equal(t, ir.TriggerTypeRetry, status.TriggerType)
	assert.Zero(t, status.AutoRetryCount)

	items, err := f.th.QueueStore.List(f.th.Context, "retry-queue")
	require.NoError(t, err)
	require.Len(t, items, 1)
	data, err := items[0].Data()
	require.NoError(t, err)
	assert.Equal(t, f.dag.Name, data.Name)
	assert.Equal(t, runID, data.ID)
}

func TestExplicitEnvParityAcrossDirectStartAndQueueRetry(t *testing.T) {
	const rawVar = "QUEUE_EXPLICIT_ENV_SECRET"

	prevValue, hadPrev := os.LookupEnv(rawVar)
	require.NoError(t, os.Setenv(rawVar, "from-host"))
	t.Cleanup(func() {
		if hadPrev {
			_ = os.Setenv(rawVar, prevValue)
			return
		}
		_ = os.Unsetenv(rawVar)
	})

	f := newFixture(t, fmt.Sprintf(`
name: queue-explicit-env
queue: queue-explicit-env
env:
  - EXPORTED_SECRET: ${%s}
steps:
  - name: capture
    run: %q
    output: RESULT
`, rawVar, test.EnvOutput("EXPORTED_SECRET", rawVar)), WithQueue("queue-explicit-env"), WithGlobalQueue("queue-explicit-env", 1))

	test.RunBuiltCLI(t, f.th.Helper, []string{rawVar + "=from-host"}, "start", f.dag.Location)

	directStatus, err := f.th.DAGRunMgr.GetLatestStatus(f.th.Context, f.dag)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, directStatus.Status)
	directOutput := test.StatusOutputValue(t, &directStatus, "RESULT")
	directParts := strings.SplitN(directOutput, "|", 2)
	require.Len(t, directParts, 2)
	require.Equal(t, "from-host", directParts[0])
	require.Empty(t, directParts[1])

	queuedRunID := "queued-explicit-env-run"
	test.RunBuiltCLI(t, f.th.Helper, []string{rawVar + "=from-host"}, "enqueue", "--run-id", queuedRunID, f.dag.Location)
	f.runIDs = append(f.runIDs, queuedRunID)

	queueProcessor := scheduler.NewQueueProcessor(
		f.th.QueueStore,
		f.th.DAGRunRepository,
		f.th.ProcRepository,
		scheduler.NewDAGExecutor(
			coordinator.New(f.th.ServiceRegistry, test.CoordinatorClientConfig(f.th.Config.Paths.DataDir)),
			f.th.SubCmdBuilder,
			f.th.Config.DefaultExecMode,
			f.th.Config.Paths.BaseConfig,
			nil,
		),
		config.Queues{
			Enabled: true,
			Config: []config.QueueConfig{
				{Name: "queue-explicit-env", MaxActiveRuns: 1},
			},
		},
	)
	queueProcessor.ProcessQueueItems(f.th.Context, "queue-explicit-env")

	f.WaitForStatus(queuedRunID, ir.Succeeded, 10*time.Second)

	queuedStatus := f.MustStatus(queuedRunID)
	queuedOutput := test.StatusOutputValue(t, queuedStatus, "RESULT")
	queuedParts := strings.SplitN(queuedOutput, "|", 2)
	require.Len(t, queuedParts, 2)
	require.Equal(t, directParts[0], queuedParts[0])
	require.Equal(t, directParts[1], queuedParts[1])
}

// The retry scanner queues a DAG-level retry of a failed scheduled run in the
// retry window, and the retry runs without running the failure handler again:
// a run with a finish time, one with only a creation time, and one that a newer
// scheduled run follows. A DAG that turns off the retry policy of base.yaml
// gets no retry. One scheduler serves all the DAGs, so the scan that queues
// the retries checks the run that gets none as well.
func TestSchedulerRetryScanner(t *testing.T) {
	retryDAG := func(name, markerPath string) string {
		return fmt.Sprintf(`
type: graph
name: %s
queue: %s
retry_policy:
  limit: 1
  interval_sec: 1
  backoff: false
  max_interval_sec: 1
handler_on:
  failure:
    run: %q
steps:
  - id: retry_step
    run: echo retried
`, name, name, intgharness.PortableCommands().WriteFile(markerPath, "failed"))
	}
	dir := t.TempDir()
	eligibleMarker := filepath.Join(dir, "eligible.marker")
	newerMarker := filepath.Join(dir, "newer.marker")

	eligible := newFixture(t, retryDAG("retry-eligible", eligibleMarker),
		WithGlobalQueue("retry-eligible", 1),
		WithGlobalQueue("retry-no-finish", 1),
		WithGlobalQueue("retry-newer", 1),
		WithGlobalQueue("retry-disabled", 1),
		WithRetryWindow(48*time.Hour),
	)
	require.NoError(t, os.WriteFile(eligible.th.Config.Paths.BaseConfig, []byte(`
retry_policy:
  limit: 1
  interval_sec: 1
  backoff: false
  max_interval_sec: 1
`), 0600))
	noFinish := eligible.addDAG(retryDAG("retry-no-finish", filepath.Join(dir, "no-finish.marker")))
	newer := eligible.addDAG(retryDAG("retry-newer", newerMarker))
	disabled := eligible.addDAG(`
type: graph
name: retry-disabled
queue: retry-disabled
retry_policy:
  limit: 0
steps:
  - id: retry_step
    run: echo retried
`)
	require.NotNil(t, disabled.dag.RetryPolicy)
	require.Equal(t, 0, disabled.dag.RetryPolicy.Limit)

	failedAt := time.Now().UTC().Add(-30 * time.Second)
	eligibleRun := eligible.FailedRunWithMetadata(runStatusOptions{
		StartedAt:    failedAt.Add(-5 * time.Second),
		FinishedAt:   failedAt,
		ScheduleTime: failedAt.Add(-time.Minute),
		TriggerType:  ir.TriggerTypeScheduler,
	})
	noFinishRun := noFinish.FailedRunWithMetadata(runStatusOptions{
		CreatedAt:    failedAt,
		StartedAt:    failedAt.Add(-5 * time.Second),
		ScheduleTime: failedAt.Add(-time.Minute),
		TriggerType:  ir.TriggerTypeScheduler,
	})
	disabledRun := disabled.FailedRunWithMetadata(runStatusOptions{
		StartedAt:    failedAt.Add(-5 * time.Second),
		FinishedAt:   failedAt,
		ScheduleTime: failedAt.Add(-time.Minute),
		TriggerType:  ir.TriggerTypeScheduler,
	})

	now := time.Now().UTC()
	midnight := retryScanReferenceMidnight(now)
	newerRun := newer.FailedRunWithMetadata(runStatusOptions{
		StartedAt:    midnight.Add(2*time.Minute - 5*time.Second),
		FinishedAt:   midnight.Add(2 * time.Minute),
		ScheduleTime: midnight.Add(-10 * time.Minute),
		TriggerType:  ir.TriggerTypeScheduler,
	})
	_ = newer.RunningRunWithMetadata(runStatusOptions{
		StartedAt:    now.Add(-time.Minute),
		ScheduleTime: midnight.Add(-time.Minute),
		TriggerType:  ir.TriggerTypeScheduler,
	})

	markerModTimes := map[string]time.Time{
		eligibleMarker: prepareFailureMarker(t, eligibleMarker),
		newerMarker:    prepareFailureMarker(t, newerMarker),
	}
	disabledStatus := disabled.MustStatus(disabledRun)
	require.Equal(t, 0, disabledStatus.AutoRetryLimit)

	retried := []struct {
		f         *fixture
		runID     string
		attemptID string
	}{
		{eligible, eligibleRun, eligible.MustStatus(eligibleRun).AttemptID},
		{noFinish, noFinishRun, noFinish.MustStatus(noFinishRun).AttemptID},
		{newer, newerRun, newer.MustStatus(newerRun).AttemptID},
	}

	eligible.StartScheduler(40 * time.Second)
	defer eligible.Stop()

	for _, r := range retried {
		latest, err := r.f.WaitForStatusMatch(r.runID, 25*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				status.AttemptID != r.attemptID &&
				status.AutoRetryCount == 1
		})
		require.NoError(t, err)
		assert.Equal(t, ir.Succeeded, latest.Status, r.f.dag.Name)
		assert.NotEqual(t, r.attemptID, latest.AttemptID, r.f.dag.Name)
		assert.Equal(t, 1, latest.AutoRetryCount, r.f.dag.Name)
	}
	eligible.WaitDrain(5 * time.Second)
	for path, modTime := range markerModTimes {
		assert.Equal(t, modTime, readMarkerModTime(t, path), "the failure handler ran again: %s", path)
	}

	latest := disabled.MustStatus(disabledRun)
	assert.Equal(t, ir.Failed, latest.Status)
	assert.Equal(t, disabledStatus.AttemptID, latest.AttemptID)
	assert.Equal(t, 0, latest.AutoRetryCount)
	assert.Equal(t, 0, latest.AutoRetryLimit)
	items, err := disabled.th.QueueStore.List(disabled.th.Context, disabled.queue)
	require.NoError(t, err)
	assert.Empty(t, items)
}

// A catch-up run goes through the queue and keeps the time of its slot,
// whether it was queued the way the scheduler queues one or the scheduler
// replays its slot from the watermark it persisted.
func TestCatchupRuns(t *testing.T) {
	replayed := newFixture(t, `
name: catchup-watermark-test
schedule: "* * * * *"
catchup_window: "10m"
steps:
  - name: echo-step
    run: echo catchup-from-watermark
`)
	queued := replayed.addDAG(`
name: catchup-local-test
steps:
  - name: echo-step
    run: echo catchup-local
`)

	queuedSlot := time.Date(2026, 3, 13, 10, 0, 0, 0, time.UTC)
	queuedRun := queued.enqueueCatchup(queuedSlot)
	replayedSlot := time.Now().UTC().Truncate(time.Minute)
	replayed.seedWatermark(replayedSlot.Add(-time.Minute), replayedSlot.Add(-time.Minute))
	replayed.StartScheduler(45 * time.Second)
	defer replayed.Stop()

	for _, tt := range []struct {
		f     *fixture
		slot  time.Time
		match func(ir.DAGRunStatus) bool
	}{
		{queued, queuedSlot, func(st ir.DAGRunStatus) bool {
			return st.DAGRunID == queuedRun && st.Status == ir.Succeeded
		}},
		{replayed, replayedSlot, func(st ir.DAGRunStatus) bool {
			return st.Status == ir.Succeeded && st.TriggerType == ir.TriggerTypeCatchUp &&
				st.ScheduleTime == stringutil.FormatTime(replayedSlot)
		}},
	} {
		tt.f.WaitDrain(30 * time.Second)
		status := tt.f.waitForRecentStatus(30*time.Second, tt.match)

		require.Equal(t, ir.TriggerTypeCatchUp, status.TriggerType, tt.f.dag.Name)
		require.Equal(t, stringutil.FormatTime(tt.slot), status.ScheduleTime, tt.f.dag.Name)
		require.NotEmpty(t, status.Log, tt.f.dag.Name)
		require.FileExists(t, status.Log, tt.f.dag.Name)
	}

	items, err := queued.th.QueueStore.List(queued.th.Context, queued.queue)
	require.NoError(t, err)
	require.Empty(t, items)
}

func prepareFailureMarker(t *testing.T, markerPath string) time.Time {
	t.Helper()

	require.NoError(t, os.WriteFile(markerPath, []byte("failed"), 0644))
	modTime := time.Unix(time.Now().Add(-time.Hour).Unix(), 0).UTC()
	require.NoError(t, os.Chtimes(markerPath, modTime, modTime))
	return readMarkerModTime(t, markerPath)
}

func readMarkerModTime(t *testing.T, markerPath string) time.Time {
	t.Helper()

	info, err := os.Stat(markerPath)
	require.NoError(t, err)
	return info.ModTime()
}

func retryScanReferenceMidnight(now time.Time) time.Time {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if now.Sub(midnight) < 5*time.Minute {
		return midnight.Add(-24 * time.Hour)
	}
	return midnight
}

// A queued retry must run the steps that failed again rather than report their
// recorded result a second time.
func TestQueuedRetryRunsFailedStepAgain(t *testing.T) {
	dir := t.TempDir()
	attempts := test.ShellPath(filepath.Join(dir, "attempts"))
	gate := test.ShellPath(filepath.Join(dir, "gate"))
	work := test.ForOS(
		fmt.Sprintf("printf 'x' >> %s; [ -f %s ] && exit 0; exit 7",
			test.PosixQuote(attempts), test.PosixQuote(gate)),
		fmt.Sprintf("Add-Content -Path %s -Value 'x' -NoNewline; if (Test-Path %s) { exit 0 }; exit 7",
			test.PowerShellQuote(attempts), test.PowerShellQuote(gate)),
	)
	f := newFixture(t, fmt.Sprintf(`
type: graph
name: retry-rerun-dag
queue: retry-rerun-queue
steps:
  - id: work
    run: %q
`, work), WithQueue("retry-rerun-queue"), WithGlobalQueue("retry-rerun-queue", 1))

	f.Enqueue(1).StartScheduler(60 * time.Second)
	defer f.Stop()
	runID := f.runIDs[0]
	f.WaitForStatus(runID, ir.Failed, 25*time.Second)
	require.Equal(t, "x", readFileContent(t, filepath.Join(dir, "attempts")))

	// The step succeeds from here on, so a retry that runs it reaches success.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gate"), []byte("open"), 0600))
	f.RetryEnqueue(runID)

	f.WaitForStatus(runID, ir.Succeeded, 25*time.Second)
	assert.Equal(t, "xx", readFileContent(t, filepath.Join(dir, "attempts")))
}

// A DAG that takes its queue from base.yaml rather than its own YAML still has
// its scheduled runs paced by that queue.
func TestScheduledRunJoinsQueueFromBaseConfig(t *testing.T) {
	f := newFixture(t, `
type: graph
name: base-queue-schedule-dag
schedule: "* * * * *"
steps:
  - id: work
    run: echo scheduled
`, WithQueue("base-pool"), WithGlobalQueue("base-pool", 1))
	require.NoError(t, os.WriteFile(f.th.Config.Paths.BaseConfig, []byte("queue: base-pool\n"), 0600))

	f.StartScheduler(3 * time.Minute)
	defer f.Stop()

	var latest ir.DAGRunStatus
	f.h.Wait.EventuallyEveryWithin("expected a scheduled run to finish", queueTestTimeout(140*time.Second), 100*time.Millisecond, func() bool {
		status, err := f.th.DAGRunMgr.GetLatestStatus(f.th.Context, f.dag)
		if err != nil || status.Status != ir.Succeeded {
			return false
		}
		latest = status
		return true
	})
	assert.Equal(t, ir.TriggerTypeScheduler, latest.TriggerType)
	// Only a run the queue admitted records when it was queued.
	assert.NotEmpty(t, latest.QueuedAt, "a scheduled run of a queued DAG must wait in its queue")
}

func readFileContent(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}
