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
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBasicProcessing(t *testing.T) {
	f := newFixture(t, `
name: echo-dag
steps:
  - name: echo
    run: echo hello
`).Enqueue(3).StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitForAllStatusesAndDrain(ir.Succeeded, 20*time.Second, 35*time.Second)

	items, err := f.th.QueueStore.List(f.th.Context, f.queue)
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestParallelQueueFixturesRemainIsolated(t *testing.T) {
	parallelUnlessWindows(t)

	for i := range 2 {
		t.Run(fmt.Sprintf("fixture-%d", i), func(t *testing.T) {
			f := newFixture(t, `
name: echo-dag
steps:
  - name: echo
    run: echo hello
`).Enqueue(1).StartScheduler(20 * time.Second)
			defer f.Stop()

			f.WaitDrain(15 * time.Second)
			f.WaitForStatus(f.runIDs[0], ir.Succeeded, 10*time.Second)
		})
	}
}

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
`, test.ShellQuote(test.Sleep(time.Second)))).Enqueue(3).StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitDrain(20 * time.Second)
	times := f.collectStartTimes()
	require.Len(t, times, 3)
	for i := 1; i < len(times); i++ {
		diff := times[i].Sub(times[i-1])
		require.GreaterOrEqual(t, diff, 900*time.Millisecond,
			"Local queue should process sequentially (FIFO), not concurrently")
	}
}

func TestPriorityOrdering(t *testing.T) {
	f := newFixture(t, `
name: priority-dag
max_active_runs: 1
steps:
  - name: echo
    run: echo done
`).
		EnqueueWithPriority(queue.QueuePriorityLow).
		EnqueueWithPriority(queue.QueuePriorityLow).
		EnqueueWithPriority(queue.QueuePriorityHigh).
		EnqueueWithPriority(queue.QueuePriorityHigh).
		StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitForAllStatusesAndDrain(ir.Succeeded, 20*time.Second, 35*time.Second)

	times := f.collectStartTimes()
	require.Len(t, times, 4)
	highPriorityStart := times[2]
	if times[3].Before(highPriorityStart) {
		highPriorityStart = times[3]
	}
	lowPriorityStart := times[0]
	if times[1].Before(lowPriorityStart) {
		lowPriorityStart = times[1]
	}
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

func TestSchedulerRetryScanner(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("EligibleFailedRunRetries", func(t *testing.T) {
		markerPath := filepath.Join(t.TempDir(), "failure.marker")
		f := newFixture(t, fmt.Sprintf(`
type: graph
name: retry-dag
queue: retry-queue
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
`, intgharness.PortableCommands().WriteFile(markerPath, "failed")), WithQueue("retry-queue"), WithGlobalQueue("retry-queue", 1))

		failedAt := time.Now().UTC().Add(-30 * time.Second)
		runID := f.FailedRunWithMetadata(runStatusOptions{
			StartedAt:    failedAt.Add(-5 * time.Second),
			FinishedAt:   failedAt,
			ScheduleTime: failedAt.Add(-time.Minute),
			TriggerType:  ir.TriggerTypeScheduler,
		})
		markerModTime := prepareFailureMarker(t, markerPath)
		originalAttemptID := f.MustStatus(runID).AttemptID

		f.StartScheduler(40 * time.Second)
		defer f.Stop()

		latest, err := f.WaitForStatusMatch(runID, 25*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				status.AttemptID != originalAttemptID &&
				status.AutoRetryCount == 1
		})
		require.NoError(t, err)
		assert.Equal(t, ir.Succeeded, latest.Status)
		assert.NotEqual(t, originalAttemptID, latest.AttemptID)
		assert.Equal(t, 1, latest.AutoRetryCount)

		f.WaitDrain(5 * time.Second)
		assert.Equal(t, markerModTime, readMarkerModTime(t, markerPath))
	})

	t.Run("MissingFinishedAtStillRetriesViaCreatedAt", func(t *testing.T) {
		markerPath := filepath.Join(t.TempDir(), "failure.marker")
		f := newFixture(t, fmt.Sprintf(`
type: graph
name: retry-dag
queue: retry-queue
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
`, intgharness.PortableCommands().WriteFile(markerPath, "failed")), WithQueue("retry-queue"), WithGlobalQueue("retry-queue", 1))

		failedAt := time.Now().UTC().Add(-30 * time.Second)
		runID := f.FailedRunWithMetadata(runStatusOptions{
			CreatedAt:    failedAt,
			StartedAt:    failedAt.Add(-5 * time.Second),
			ScheduleTime: failedAt.Add(-time.Minute),
			TriggerType:  ir.TriggerTypeScheduler,
		})
		originalAttemptID := f.MustStatus(runID).AttemptID

		f.StartScheduler(40 * time.Second)
		defer f.Stop()

		latest, err := f.WaitForStatusMatch(runID, 25*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				status.AttemptID != originalAttemptID &&
				status.AutoRetryCount == 1
		})
		require.NoError(t, err)
		assert.Equal(t, ir.Succeeded, latest.Status)
		assert.NotEqual(t, originalAttemptID, latest.AttemptID)
		assert.Equal(t, 1, latest.AutoRetryCount)
	})

	t.Run("DisabledByChildSkipsInheritedBaseRetryPolicy", func(t *testing.T) {
		f := newFixture(t, `
type: graph
name: retry-disabled-dag
queue: retry-disabled-queue
retry_policy:
  limit: 0
steps:
  - id: retry_step
    run: echo retried
`, WithQueue("retry-disabled-queue"), WithGlobalQueue("retry-disabled-queue", 1))

		require.NoError(t, os.WriteFile(f.th.Config.Paths.BaseConfig, []byte(`
retry_policy:
  limit: 1
  interval_sec: 1
  backoff: false
  max_interval_sec: 1
`), 0600))

		dag, err := spec.Load(f.th.Context, f.dag.Location, spec.WithBaseConfig(f.th.Config.Paths.BaseConfig))
		require.NoError(t, err)
		f.dag = dag
		require.NotNil(t, f.dag.RetryPolicy)
		require.Equal(t, 0, f.dag.RetryPolicy.Limit)

		failedAt := time.Now().UTC().Add(-30 * time.Second)
		runID := f.FailedRunWithMetadata(runStatusOptions{
			StartedAt:    failedAt.Add(-5 * time.Second),
			FinishedAt:   failedAt,
			ScheduleTime: failedAt.Add(-time.Minute),
			TriggerType:  ir.TriggerTypeScheduler,
		})
		originalStatus := f.MustStatus(runID)
		originalAttemptID := originalStatus.AttemptID
		require.Equal(t, 0, originalStatus.AutoRetryLimit)

		f.StartScheduler(10 * time.Second)
		defer f.Stop()

		require.Never(t, func() bool {
			status, err := f.Status(runID)
			if err != nil {
				return false
			}
			return status.AttemptID != originalAttemptID ||
				status.Status != ir.Failed ||
				status.AutoRetryCount != 0
		}, 3*time.Second, 100*time.Millisecond)

		latest := f.MustStatus(runID)
		assert.Equal(t, ir.Failed, latest.Status)
		assert.Equal(t, originalAttemptID, latest.AttemptID)
		assert.Equal(t, 0, latest.AutoRetryCount)
		assert.Equal(t, 0, latest.AutoRetryLimit)

		items, err := f.th.QueueStore.List(f.th.Context, "retry-disabled-queue")
		require.NoError(t, err)
		assert.Empty(t, items)
	})

	t.Run("NewerScheduledRunDoesNotSuppressRetry", func(t *testing.T) {
		markerPath := filepath.Join(t.TempDir(), "failure.marker")
		f := newFixture(t, fmt.Sprintf(`
type: graph
name: retry-dag
queue: retry-queue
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
`, intgharness.PortableCommands().WriteFile(markerPath, "failed")), WithQueue("retry-queue"), WithGlobalQueue("retry-queue", 1), WithRetryWindow(48*time.Hour))

		now := time.Now().UTC()
		midnight := retryScanReferenceMidnight(now)
		failedFinishedAt := midnight.Add(2 * time.Minute)
		failedScheduleTime := midnight.Add(-10 * time.Minute)
		newerScheduleTime := midnight.Add(-time.Minute)

		runID := f.FailedRunWithMetadata(runStatusOptions{
			StartedAt:    failedFinishedAt.Add(-5 * time.Second),
			FinishedAt:   failedFinishedAt,
			ScheduleTime: failedScheduleTime,
			TriggerType:  ir.TriggerTypeScheduler,
		})
		_ = f.RunningRunWithMetadata(runStatusOptions{
			StartedAt:    now.Add(-time.Minute),
			ScheduleTime: newerScheduleTime,
			TriggerType:  ir.TriggerTypeScheduler,
		})
		markerModTime := prepareFailureMarker(t, markerPath)
		originalAttemptID := f.MustStatus(runID).AttemptID

		f.StartScheduler(35 * time.Second)
		defer f.Stop()

		latest, err := f.WaitForStatusMatch(runID, 25*time.Second, func(status *ir.DAGRunStatus) bool {
			return status.Status == ir.Succeeded &&
				status.AttemptID != originalAttemptID &&
				status.AutoRetryCount == 1
		})
		require.NoError(t, err)
		assert.Equal(t, ir.Succeeded, latest.Status)
		assert.NotEqual(t, originalAttemptID, latest.AttemptID)
		assert.Equal(t, 1, latest.AutoRetryCount)
		assert.Equal(t, markerModTime, readMarkerModTime(t, markerPath))
	})
}

func TestCatchupQueuedHappyPath(t *testing.T) {
	scheduleTime := time.Date(2026, 3, 13, 10, 0, 0, 0, time.UTC)

	f := newFixture(t, `
name: catchup-local-test
steps:
  - name: echo-step
    run: echo catchup-local
`)

	runID := f.enqueueCatchup(scheduleTime)
	f.StartScheduler(30 * time.Second)
	defer f.Stop()

	f.WaitDrain(25 * time.Second)
	status := f.waitForRecentStatus(25*time.Second, func(st ir.DAGRunStatus) bool {
		return st.DAGRunID == runID && st.Status == ir.Succeeded
	})

	require.Equal(t, ir.TriggerTypeCatchUp, status.TriggerType)
	require.Equal(t, stringutil.FormatTime(scheduleTime), status.ScheduleTime)
	require.NotEmpty(t, status.Log)
	require.FileExists(t, status.Log)

	items, err := f.th.QueueStore.List(f.th.Context, f.queue)
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestSchedulerCatchupFromPersistedWatermark(t *testing.T) {
	f := newFixture(t, `
name: catchup-watermark-test
schedule: "* * * * *"
catchup_window: "10m"
steps:
  - name: echo-step
    run: echo catchup-from-watermark
`)

	scheduledTime := time.Now().UTC().Truncate(time.Minute)
	f.seedWatermark(scheduledTime.Add(-time.Minute), scheduledTime.Add(-time.Minute))
	f.StartScheduler(45 * time.Second)
	defer f.Stop()

	f.WaitDrain(30 * time.Second)
	status := f.waitForRecentStatus(30*time.Second, func(st ir.DAGRunStatus) bool {
		return st.Status == ir.Succeeded &&
			st.TriggerType == ir.TriggerTypeCatchUp &&
			st.ScheduleTime == stringutil.FormatTime(scheduledTime)
	})

	require.Equal(t, ir.TriggerTypeCatchUp, status.TriggerType)
	require.Equal(t, stringutil.FormatTime(scheduledTime), status.ScheduleTime)
	require.NotEmpty(t, status.Log)
	require.FileExists(t, status.Log)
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
	f.h.Wait.EventuallyEveryWithin("expected a scheduled run to finish", queueTestTimeout(140*time.Second), time.Second, func() bool {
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
