// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// fixture provides setup for queue integration tests.
type fixture struct {
	t            *testing.T
	th           test.Command
	h            intgharness.Harness
	dag          *ir.DAG
	queue        string
	runIDs       []string
	schedDone    chan error
	cancel       context.CancelFunc
	globalQueues []config.QueueConfig
	retryWindow  time.Duration
	procConfig   *procConfig
	schedConfig  *schedulerConfig
	alone        bool
}

type procConfig struct {
	heartbeatInterval time.Duration
	staleThreshold    time.Duration
}

type schedulerConfig struct {
	zombieDetectionInterval time.Duration
	failureThreshold        int
}

// parallelUnlessWindows marks t parallel except on Windows, where queue tests
// run one at a time. A test that only groups subtests calls it as well, so
// it does not hold back the other tests while its subtests run.
func parallelUnlessWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Parallel()
	}
}

// newFixture creates a new queue integration test fixture.
func newFixture(t *testing.T, dagYAML string, opts ...func(*fixture)) *fixture {
	t.Helper()

	f := &fixture{t: t, schedDone: make(chan error, 1)}

	for _, opt := range opts {
		opt(f)
	}
	if !f.alone {
		parallelUnlessWindows(t)
	}

	helperOpts := []test.HelperOption{
		test.WithBuiltExecutable(),
		test.WithConfigMutator(func(c *config.Config) {
			c.Queues.Enabled = true
			if len(f.globalQueues) > 0 {
				c.Queues.Config = f.globalQueues
			}
			if f.retryWindow > 0 {
				c.Scheduler.RetryFailureWindow = f.retryWindow
			}
			c.Scheduler.Port = 0
			if f.procConfig != nil {
				c.Proc.HeartbeatInterval = f.procConfig.heartbeatInterval
				c.Proc.StaleThreshold = f.procConfig.staleThreshold
			}
			if f.schedConfig != nil {
				c.Scheduler.ZombieDetectionInterval = f.schedConfig.zombieDetectionInterval
				c.Scheduler.FailureThreshold = f.schedConfig.failureThreshold
			}
		}),
	}
	f.th = test.SetupCommand(t, helperOpts...)
	f.h = intgharness.New(t, f.th.Helper)

	require.NoError(t, os.MkdirAll(f.th.Config.Paths.DAGsDir, 0755))
	dagFile := filepath.Join(f.th.Config.Paths.DAGsDir, "test.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(dagYAML), 0644))

	dag, err := spec.Load(f.th.Context, dagFile)
	require.NoError(t, err)
	f.dag = dag
	if f.queue == "" {
		f.queue = dag.ProcGroup()
	}

	t.Cleanup(f.cleanup)
	return f
}

// addDAG writes another DAG beside the fixture DAG and returns a fixture for
// it, so that one scheduler serves both. The scheduler loads it when it starts,
// and only the fixture that started the scheduler stops it.
func (f *fixture) addDAG(dagYAML string) *fixture {
	f.t.Helper()
	file, err := os.CreateTemp(f.th.Config.Paths.DAGsDir, "dag-*.yaml")
	require.NoError(f.t, err)
	_, err = file.WriteString(dagYAML)
	require.NoError(f.t, errors.Join(err, file.Close()))
	dag, err := spec.Load(f.th.Context, file.Name(), spec.WithBaseConfig(f.th.Config.Paths.BaseConfig))
	require.NoError(f.t, err)

	sibling := *f
	sibling.dag, sibling.queue, sibling.runIDs = dag, dag.ProcGroup(), nil
	return &sibling
}

func (f *fixture) Run(runID string) intgharness.RunProbe {
	return f.h.Run(ir.NewDAGRunRef(f.dag.Name, runID), f.queue)
}

func (f *fixture) Marker(path string) intgharness.Marker {
	return f.h.Marker(path)
}

func queueTestTimeout(timeout time.Duration) time.Duration {
	switch {
	case runtime.GOOS == "windows" && raceEnabled():
		return timeout * 8
	case runtime.GOOS == "windows":
		return timeout * 4
	case raceEnabled():
		return timeout * 2
	default:
		return timeout
	}
}

func queueTestConcurrencyAllowance(maxDiff time.Duration) time.Duration {
	switch {
	case runtime.GOOS == "windows" && raceEnabled():
		return maxDiff + time.Second
	case runtime.GOOS == "windows":
		return maxDiff + 500*time.Millisecond
	default:
		return maxDiff
	}
}

// WithQueue sets a custom queue name.
func WithQueue(name string) func(*fixture) {
	return func(f *fixture) { f.queue = name }
}

// WithGlobalQueue adds a global queue configuration.
func WithGlobalQueue(name string, maxActiveRuns int) func(*fixture) {
	return func(f *fixture) {
		f.globalQueues = append(f.globalQueues, config.QueueConfig{
			Name:          name,
			MaxActiveRuns: maxActiveRuns,
		})
	}
}

// WithoutParallelTests runs the test before the parallel tests start, for a
// test that bounds how far apart its runs start: the load of other tests
// delays process starts by more than that bound.
func WithoutParallelTests() func(*fixture) {
	return func(f *fixture) { f.alone = true }
}

// WithRetryWindow overrides scheduler.retry_failure_window for the fixture.
func WithRetryWindow(window time.Duration) func(*fixture) {
	return func(f *fixture) { f.retryWindow = window }
}

func WithProcConfig(heartbeatInterval, staleThreshold time.Duration) func(*fixture) {
	return func(f *fixture) {
		f.procConfig = &procConfig{
			heartbeatInterval: heartbeatInterval,
			staleThreshold:    staleThreshold,
		}
	}
}

func WithZombieConfig(zombieDetectionInterval time.Duration, failureThreshold int) func(*fixture) {
	return func(f *fixture) {
		f.schedConfig = &schedulerConfig{
			zombieDetectionInterval: zombieDetectionInterval,
			failureThreshold:        failureThreshold,
		}
	}
}

// Enqueue adds n DAG runs to the queue.
func (f *fixture) Enqueue(n int) *fixture {
	f.runIDs = make([]string, n)
	for i := range n {
		f.runIDs[i] = f.enqueueOne()
	}
	return f
}

func (f *fixture) enqueueOne() string {
	return f.enqueueWithPriority(queue.QueuePriorityLow)
}

func (f *fixture) enqueueWithPriority(priority queue.QueuePriority) string {
	id := uuid.New().String()
	att, err := f.th.DAGRunRepository.CreateAttempt(f.th.Context, f.dag, time.Now(), id, persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	logFile := filepath.Join(f.th.Config.Paths.LogDir, f.dag.Name, id+".log")
	require.NoError(f.t, os.MkdirAll(filepath.Dir(logFile), 0755))
	st := ir.NewStatusBuilder(f.dag).Create(id, ir.Queued, 0, time.Time{},
		ir.WithLogFilePath(logFile),
		ir.WithAttemptID(att.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(f.dag.Name, id), ir.DAGRunRef{}),
	)
	require.NoError(f.t, att.Open(f.th.Context))
	require.NoError(f.t, att.Write(f.th.Context, st))
	require.NoError(f.t, att.Close(f.th.Context))
	require.NoError(f.t, f.th.QueueStore.Enqueue(f.th.Context, f.queue, priority, ir.NewDAGRunRef(f.dag.Name, id)))
	return id
}

func (f *fixture) enqueueCatchup(scheduleTime time.Time) string {
	return f.enqueueByScheduler(ir.TriggerTypeCatchUp, scheduleTime)
}

// enqueueByScheduler queues a run the way the scheduler does.
func (f *fixture) enqueueByScheduler(triggerType ir.TriggerType, scheduleTime time.Time) string {
	runID, err := ir.NewDAGRunID()
	require.NoError(f.t, err)
	require.NoError(f.t, scheduler.EnqueueCatchupRun(
		f.th.Context,
		f.th.DAGRunRepository,
		f.th.QueueStore,
		f.th.Config.Paths.LogDir,
		f.th.Config.Paths.ArtifactDir,
		f.th.Config.Paths.BaseConfig,
		"",
		f.dag.FileName(),
		f.dag,
		runID,
		triggerType,
		scheduleTime,
		ir.ScheduleWindow{},
		"",
		"",
	))
	f.runIDs = append(f.runIDs, runID)
	return runID
}

// EnqueueWithPriority adds a single DAG run with specified priority.
func (f *fixture) EnqueueWithPriority(priority queue.QueuePriority) *fixture {
	f.runIDs = append(f.runIDs, f.enqueueWithPriority(priority))
	return f
}

// StartScheduler starts the scheduler in background.
func (f *fixture) StartScheduler(timeout time.Duration) *fixture {
	var ctx context.Context
	ctx, f.cancel = context.WithTimeout(f.th.Context, queueTestTimeout(timeout))
	home := filepath.Dir(f.th.Config.Paths.DAGsDir)
	go func() {
		th := f.th
		th.Context = ctx
		f.schedDone <- th.ExecuteCommand(cmd.Scheduler(), test.CmdTest{
			Args:        []string{"scheduler", "--dagu-home", home},
			ExpectedOut: []string{"Scheduler started"},
		})
	}()
	return f
}

// WaitDrain waits for the queue to empty.
func (f *fixture) WaitDrain(timeout time.Duration) *fixture {
	timeout = queueTestTimeout(timeout)
	f.h.Wait.EventuallyEveryWithin(fmt.Sprintf("timed out waiting for queue %s to drain", f.queue), timeout, 200*time.Millisecond, func() bool {
		items, err := f.th.QueueStore.List(f.th.Context, f.queue)
		return err == nil && len(items) == 0
	})
	return f
}

func (f *fixture) WaitForStatus(runID string, expected ir.Status, timeout time.Duration) *fixture {
	f.t.Helper()
	f.Run(runID).RequireStatusWithin(expected, queueTestTimeout(timeout))
	return f
}

func (f *fixture) WaitForStatusIn(runID string, expected []ir.Status, timeout time.Duration) *fixture {
	f.t.Helper()
	f.Run(runID).RequireStatusInWithin(expected, queueTestTimeout(timeout))
	return f
}

func (f *fixture) WaitForAllStatuses(expected ir.Status, timeout time.Duration) *fixture {
	f.t.Helper()
	for _, runID := range f.runIDs {
		f.WaitForStatus(runID, expected, timeout)
	}
	return f
}

func (f *fixture) WaitForAllStatusesAndDrain(expected ir.Status, statusTimeout, drainTimeout time.Duration) *fixture {
	f.t.Helper()
	f.WaitForAllStatuses(expected, statusTimeout)
	f.WaitDrain(drainTimeout)
	return f
}

func (f *fixture) WaitForAllStopped(timeout time.Duration) *fixture {
	f.t.Helper()
	timeout = queueTestTimeout(timeout)
	f.h.Wait.EventuallyEveryWithin("timed out waiting for queued runs to stop", timeout, 50*time.Millisecond, func() bool {
		for _, runID := range f.runIDs {
			alive, err := f.th.ProcRepository.IsRunAlive(f.th.Context, f.queue, ir.NewDAGRunRef(f.dag.Name, runID))
			if err != nil || alive {
				return false
			}
		}
		return true
	})
	return f
}

func (f *fixture) RequireRunHeartbeatAdvance(runID string, timeout time.Duration) *fixture {
	f.t.Helper()
	f.Run(runID).RequireHeartbeatAdvanceWithin(queueTestTimeout(timeout))
	return f
}

func (f *fixture) RequireProcFileMissing(path string, timeout time.Duration) *fixture {
	f.t.Helper()
	f.h.Wait.EventuallyEveryWithin("expected proc file to be removed: "+path, queueTestTimeout(timeout), 50*time.Millisecond, func() bool {
		_, err := os.Stat(path)
		return os.IsNotExist(err)
	})
	return f
}

func (f *fixture) RequireProcEntryStale(runID string, timeout time.Duration) *fixture {
	f.t.Helper()
	f.h.Wait.EventuallyEveryWithin("expected stale proc entry to be visible", queueTestTimeout(timeout), 50*time.Millisecond, func() bool {
		entries, err := f.th.ProcRepository.ListEntries(f.th.Context, f.dag.ProcGroup())
		if err != nil {
			return false
		}
		for _, entry := range entries {
			if entry.Meta.DAGRunID == runID {
				return !entry.Fresh
			}
		}
		return false
	})
	return f
}

func (f *fixture) WaitForStartedFiles(startedDir string, want int, timeout time.Duration) *fixture {
	f.t.Helper()
	f.h.Wait.EventuallyEveryWithin(fmt.Sprintf("expected at least %d started files in %s", want, startedDir), queueTestTimeout(timeout), 50*time.Millisecond, func() bool {
		entries, err := os.ReadDir(startedDir)
		return err == nil && len(entries) >= want
	})
	return f
}

// logLines counts the lines the fixture's scheduler logged that contain all
// of parts.
func (f *fixture) logLines(parts ...string) int {
	n := 0
lines:
	for line := range strings.Lines(f.th.LoggingOutput.String()) {
		for _, part := range parts {
			if !strings.Contains(line, part) {
				continue lines
			}
		}
		n++
	}
	return n
}

// Stop stops the scheduler.
func (f *fixture) Stop() {
	if f.cancel != nil {
		f.cancel()
	}
	f.th.Cancel()
	select {
	case err := <-f.schedDone:
		require.NoError(f.t, err)
	case <-time.After(5 * time.Second):
	}
}

// Status returns the latest persisted status for the given DAG run.
func (f *fixture) Status(runID string) (*ir.DAGRunStatus, error) {
	ctx := f.th.Context
	cancel := func() {}
	if ctx.Err() != nil {
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	}
	defer cancel()

	ref := ir.NewDAGRunRef(f.dag.Name, runID)
	repository := file.NewDAGRunRepository(f.th.Config)
	attempt, err := repository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatus(ctx)
}

// MustStatus returns the latest persisted status and fails the test on error.
func (f *fixture) MustStatus(runID string) *ir.DAGRunStatus {
	f.t.Helper()
	status, err := f.Status(runID)
	require.NoError(f.t, err)
	return status
}

func (f *fixture) WaitForStatusMatch(
	runID string,
	timeout time.Duration,
	match func(*ir.DAGRunStatus) bool,
) (*ir.DAGRunStatus, error) {
	f.t.Helper()

	timeout = queueTestTimeout(timeout)
	matched := f.Run(runID).RequireStatusMatchWithin(fmt.Sprintf("timed out waiting for matching status for run %s", runID), timeout, match)
	return matched, nil
}

// AssertConcurrent verifies all DAGs started within maxDiff of each other.
func (f *fixture) AssertConcurrent(maxDiff time.Duration) {
	maxDiff = queueTestConcurrencyAllowance(maxDiff)
	times := f.collectStartTimes()
	var max time.Duration
	for i := range times {
		for j := i + 1; j < len(times); j++ {
			if d := times[i].Sub(times[j]).Abs(); d > max {
				max = d
			}
		}
	}
	f.t.Logf("Start times: %v, max diff: %v", times, max)
	require.LessOrEqual(f.t, max, maxDiff)
}

func (f *fixture) collectStartTimes() []time.Time {
	var times []time.Time
	for _, id := range f.runIDs {
		var startedAt string
		f.h.Wait.EventuallyEveryWithin(fmt.Sprintf("timed out waiting for run %s to record a start time", id), queueTestTimeout(10*time.Second), 50*time.Millisecond, func() bool {
			st, err := f.Status(id)
			if err != nil {
				return false
			}
			if st.StartedAt == "" {
				return false
			}
			startedAt = st.StartedAt
			return true
		})

		t, err := stringutil.ParseTime(startedAt)
		require.NoError(f.t, err)
		times = append(times, t)
	}
	return times
}

func (f *fixture) waitForRecentStatus(timeout time.Duration, match func(ir.DAGRunStatus) bool) ir.DAGRunStatus {
	f.t.Helper()

	var matched ir.DAGRunStatus
	timeout = queueTestTimeout(timeout)
	f.h.Wait.EventuallyEveryWithin("timed out waiting for recent status match", timeout, 200*time.Millisecond, func() bool {
		statuses, err := f.th.DAGRunRepository.RecentStatuses(f.th.Context, f.dag.Name, 10)
		if err != nil {
			return false
		}
		for _, status := range statuses {
			if match(status) {
				matched = status
				return true
			}
		}
		return false
	})

	return matched
}

type runStatusOptions struct {
	RunID          string
	CreatedAt      time.Time
	StartedAt      time.Time
	FinishedAt     time.Time
	QueuedAt       time.Time
	ScheduleTime   time.Time
	AutoRetryCount int
	TriggerType    ir.TriggerType
}

func (f *fixture) writeRunStatus(status ir.Status, opts runStatusOptions) string {
	runID := opts.RunID
	if runID == "" {
		runID = uuid.New().String()
	}

	att, err := f.th.DAGRunRepository.CreateAttempt(f.th.Context, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	logFile := filepath.Join(f.th.Config.Paths.LogDir, f.dag.Name, runID+".log")
	require.NoError(f.t, os.MkdirAll(filepath.Dir(logFile), 0755))

	startedAt := opts.StartedAt
	if startedAt.IsZero() && status.IsActive() {
		startedAt = time.Now()
	}

	statusOpts := []ir.StatusOption{
		ir.WithLogFilePath(logFile),
		ir.WithAttemptID(att.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(f.dag.Name, runID), ir.DAGRunRef{}),
		ir.WithAutoRetryCount(opts.AutoRetryCount),
	}
	if !opts.CreatedAt.IsZero() {
		statusOpts = append(statusOpts, ir.WithCreatedAt(opts.CreatedAt.UnixMilli()))
	}
	if !opts.FinishedAt.IsZero() {
		statusOpts = append(statusOpts, ir.WithFinishedAt(opts.FinishedAt))
	}
	if !opts.QueuedAt.IsZero() {
		statusOpts = append(statusOpts, ir.WithQueuedAt(stringutil.FormatTime(opts.QueuedAt)))
	}
	if !opts.ScheduleTime.IsZero() {
		statusOpts = append(statusOpts, ir.WithScheduleTime(stringutil.FormatTime(opts.ScheduleTime)))
	}
	if opts.TriggerType != ir.TriggerTypeUnknown {
		statusOpts = append(statusOpts, ir.WithTriggerType(opts.TriggerType))
	}

	st := ir.NewStatusBuilder(f.dag).Create(runID, status, 0, startedAt, statusOpts...)
	require.NoError(f.t, att.Open(f.th.Context))
	require.NoError(f.t, att.Write(f.th.Context, st))
	require.NoError(f.t, att.Close(f.th.Context))
	return runID
}

// FailedRun creates a failed attempt, simulating a completed but failed run.
func (f *fixture) FailedRun() *fixture {
	f.FailedRunWithMetadata(runStatusOptions{
		StartedAt:  time.Now(),
		FinishedAt: time.Now(),
	})
	return f
}

// FailedRunWithMetadata creates a failed DAG run with explicit persisted metadata.
func (f *fixture) FailedRunWithMetadata(opts runStatusOptions) string {
	runID := f.writeRunStatus(ir.Failed, opts)
	f.runIDs = append(f.runIDs, runID)
	return runID
}

// RunningRunWithMetadata creates a running DAG run with explicit persisted metadata.
func (f *fixture) RunningRunWithMetadata(opts runStatusOptions) string {
	return f.writeRunStatus(ir.Running, opts)
}

// RetryEnqueue enqueues a previously failed run for retry using queue.EnqueueRetry.
func (f *fixture) RetryEnqueue(runID string) *fixture {
	_, err := queue.EnqueueRetry(
		f.th.Context,
		f.th.DAGRunRepository,
		f.th.QueueStore,
		f.dag,
		f.MustStatus(runID),
		queue.EnqueueRetryOptions{Processes: f.th.ProcRepository},
	)
	require.NoError(f.t, err)
	return f
}

func (f *fixture) cleanup() {
	if f.cancel != nil {
		f.cancel()
	}
}

func (f *fixture) seedWatermark(lastTick, lastScheduledTime time.Time) {
	f.t.Helper()

	stateStore := persiststore.NewSchedulerStateStore(
		file.NewCollection(filepath.Join(f.th.Config.Paths.DataDir, "scheduler")),
	)
	state := &schedulerstate.State{
		LastTick: lastTick,
		DAGs: map[string]schedulerstate.DAGWatermark{
			f.dag.Name: {LastScheduledTime: lastScheduledTime},
		},
	}
	require.NoError(f.t, stateStore.Save(f.th.Context, state))
}
