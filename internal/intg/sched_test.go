// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/service/scheduler"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/dagucloud/dagu/v3/internal/test/intgharness"
	"github.com/stretchr/testify/require"
)

// TestCronScheduleRunsTwice verifies that a DAG with */1 * * * * schedule
// runs twice in two minutes.
func TestCronScheduleRunsTwice(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Parallel()
	}

	tmpDir, err := os.MkdirTemp("", "dagu-cron-test-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	dagsDir := filepath.Join(tmpDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	// Exercise live cron slots independently of inherited catch-up defaults.
	dagContent := `name: cron-test
schedule: "*/1 * * * *"
catchup_window: ""
steps:
  - name: test-step
    run: echo "hello"
`
	dagFile := filepath.Join(dagsDir, "cron-test.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(dagContent), 0644))

	th := test.SetupScheduler(t, test.WithDAGsDir(dagsDir))
	schedulerInstance, err := th.NewSchedulerInstance(t)
	require.NoError(t, err)

	var dispatchCount atomic.Int32
	var dispatchMu sync.Mutex
	var dispatchTimes []time.Time
	schedulerInstance.SetDispatchFunc(func(_ context.Context, entry scheduler.DAGEntry, _ string, trigger ir.TriggerType, scheduled time.Time, _ string) error {
		dag := entry.DAG
		if dag != nil && dag.Name == "cron-test" && trigger == ir.TriggerTypeScheduler {
			dispatchMu.Lock()
			dispatchTimes = append(dispatchTimes, scheduled)
			dispatchMu.Unlock()
			dispatchCount.Add(1)
		}
		return nil
	})

	clockBase := time.Date(2026, 1, 1, 0, 0, 59, 0, time.UTC)
	// Keep startup time stable, then advance after the first scheduled dispatch.
	schedulerInstance.SetClock(func() time.Time {
		if dispatchCount.Load() > 0 {
			return clockBase.Add(time.Minute)
		}
		return clockBase
	})

	ctx, cancel := context.WithCancel(th.Context)
	defer cancel()

	h := intgharness.New(t, th.Helper)
	probe := h.StartScheduler(ctx, schedulerInstance, th.EntryReader)

	_, err = spec.Load(th.Context, dagFile)
	require.NoError(t, err)

	probe.RequireEventually("expected cron schedule to dispatch twice", 15*time.Second, func() bool {
		return dispatchCount.Load() >= 2
	})
	probe.Stop(context.Background(), cancel, 5*time.Second)

	dispatchMu.Lock()
	defer dispatchMu.Unlock()
	require.Len(t, dispatchTimes, 2)
	for i, scheduled := range dispatchTimes {
		want := clockBase.Truncate(time.Minute).Add(time.Duration(i) * time.Minute)
		require.True(t, want.Equal(scheduled), "unexpected scheduled time: %s", scheduled)
	}
}

func TestScheduleEditWhileSuspendedDoesNotSuppressNewSlot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Parallel()
	}

	tmpDir := t.TempDir()
	dagsDir := filepath.Join(tmpDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o755))

	const dagName = "issue-2042-skip-success"
	dagPath := filepath.Join(dagsDir, dagName+".yaml")

	writeSpec := func(schedule string) {
		spec := "name: " + dagName + "\n" +
			"schedule: \"" + schedule + "\"\n" +
			"skip_if_successful: true\n" +
			"steps:\n" +
			"  - name: step\n" +
			"    command: echo \"hello\"\n"
		require.NoError(t, fileutil.WriteFileAtomic(dagPath, []byte(spec), 0o644))
	}

	oldSlot := time.Date(2026, 4, 27, 10, 0, 0, 0, time.UTC)
	newSlot := time.Date(2026, 4, 27, 10, 5, 0, 0, time.UTC)
	writeSpec("0 10 * * *")

	th := test.SetupScheduler(t, test.WithDAGsDir(dagsDir))
	dag, err := th.DAGRepository.GetDetails(th.Context, dagName, persis.DAGLoadOptions{})
	require.NoError(t, err)

	require.NoError(t, th.DAGRepository.SetSuspended(th.Context, dag.FileName(), true))
	suspended, err := th.DAGRepository.IsSuspended(th.Context, dag.FileName())
	require.NoError(t, err)
	require.True(t, suspended)

	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, oldSlot, "old-success", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	status := ir.InitialStatus(dag)
	status.DAGRunID = "old-success"
	status.AttemptID = attempt.ID()
	status.Status = ir.Succeeded
	status.TriggerType = ir.TriggerTypeScheduler
	status.ScheduleTime = stringutil.FormatTime(oldSlot)
	status.StartedAt = stringutil.FormatTime(oldSlot.Add(15 * time.Second))
	status.FinishedAt = stringutil.FormatTime(oldSlot.Add(45 * time.Second))

	require.NoError(t, attempt.Open(th.Context))
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	// The planner applies a schedule edit from its own event queue, after
	// the entry reader has it, and one write can send the edit more than
	// once. The marker DAG written after the edit shows when the planner has
	// applied all of it.
	const markerName = "issue-2042-edit-applied"
	events := newMarkedEntryReader(th.Context, th.EntryReader, markerName)
	sc, err := th.NewSchedulerInstance(t, func(deps *scheduler.Dependencies) {
		deps.EntryReader = events
	})
	require.NoError(t, err)

	var (
		dispatchCount    atomic.Int32
		lastDispatchMu   sync.Mutex
		lastDispatchTime time.Time
		lastDispatchType ir.TriggerType
	)
	sc.SetDispatchFunc(func(_ context.Context, entry scheduler.DAGEntry, _ string, trigger ir.TriggerType, scheduleTime time.Time, _ string) error {
		dag := entry.DAG
		if dag != nil && dag.Name == dagName {
			dispatchCount.Add(1)
			lastDispatchMu.Lock()
			lastDispatchType = trigger
			lastDispatchTime = scheduleTime
			lastDispatchMu.Unlock()
		}
		return nil
	})

	// The scheduler clock holds a second before the new slot while the test
	// edits the schedule and resumes the DAG, and runs from the slot once
	// released. A held clock makes the scheduler check again every second.
	var releasedAt atomic.Int64 // Unix nanoseconds; zero while the clock holds
	sc.SetClock(func() time.Time {
		released := releasedAt.Load()
		if released == 0 {
			return newSlot.Add(-time.Second)
		}
		return newSlot.Add(time.Since(time.Unix(0, released)))
	})

	ctx, cancel := context.WithCancel(th.Context)
	defer cancel()

	h := intgharness.New(t, th.Helper)
	probe := h.StartScheduler(ctx, sc, th.EntryReader)
	probe.RequireRunningWithSchedule(dagName, "0 10 * * *", 2*time.Second)

	writeSpec("5 10 * * *")

	probe.RequireLoadedSchedule(dagName, "5 10 * * *", 5*time.Second)
	// An edit the planner has not applied when the slot comes misses it, so
	// the clock is released only once the planner has every event of it.
	require.NoError(t, fileutil.WriteFileAtomic(filepath.Join(dagsDir, markerName+".yaml"),
		[]byte("steps:\n  - name: step\n    command: echo \"marker\"\n"), 0o644))
	probe.RequireEventually("expected the planner to apply the edited schedule", 5*time.Second, events.markerTaken)

	require.NoError(t, th.DAGRepository.SetSuspended(th.Context, dag.FileName(), false))
	releasedAt.Store(time.Now().UnixNano())

	// The probe sees the edit in the entry reader, and the planner applies it
	// a moment later. When the planner applies it after the clock passed the
	// new slot, the slot is a missed one and the queue runs it as a catch-up
	// instead of the dispatch function. Either way the slot runs once.
	catchUps := func() []*ir.DAGRunStatus {
		statuses, err := th.DAGRunRepository.ListStatuses(th.Context, persis.DAGRunListOptions{ExactName: dagName, AllHistory: true})
		require.NoError(t, err)
		var runs []*ir.DAGRunStatus
		for _, st := range statuses {
			if at, err := stringutil.ParseTime(st.ScheduleTime); err == nil && at.Equal(newSlot) {
				runs = append(runs, st)
			}
		}
		return runs
	}
	probe.RequireEventually("expected edited schedule to dispatch", 35*time.Second, func() bool {
		return dispatchCount.Load() > 0 || len(catchUps()) > 0
	})
	if runs := catchUps(); len(runs) > 0 {
		require.Zero(t, dispatchCount.Load(), "the slot is dispatched once")
		require.Len(t, runs, 1, "the slot is dispatched once")
		require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
	} else {
		require.Equal(t, int32(1), dispatchCount.Load(), "edited schedules should dispatch exactly once")
		lastDispatchMu.Lock()
		require.Equal(t, ir.TriggerTypeScheduler, lastDispatchType)
		require.Equal(t, newSlot, lastDispatchTime)
		lastDispatchMu.Unlock()
	}

	probe.Stop(context.Background(), cancel, 5*time.Second)
}

// observedPauseStore records the scheduler clock at each pause check, so a test
// can prove the planner evaluated a DAG at a given scheduled slot. When set,
// onCheck receives the clock of each check.
type observedPauseStore struct {
	schedulerstate.PauseStore
	now     func() time.Time
	onCheck func(time.Time)

	mu        sync.Mutex
	lastCheck time.Time
}

func (s *observedPauseStore) IsPaused(ctx context.Context) (bool, error) {
	s.observe()
	return s.PauseStore.IsPaused(ctx)
}

// Get is how the planner's guards read the pause, to tell a wake hold apart.
func (s *observedPauseStore) Get(ctx context.Context) (schedulerstate.Pause, error) {
	s.observe()
	return s.PauseStore.Get(ctx)
}

func (s *observedPauseStore) observe() {
	now := s.now()
	s.mu.Lock()
	s.lastCheck = now
	s.mu.Unlock()
	if s.onCheck != nil {
		s.onCheck(now)
	}
}

func (s *observedPauseStore) checkedAtOrAfter(t time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.lastCheck.IsZero() && !s.lastCheck.Before(t)
}

// A pause is written by the API process and must be observed by the running
// scheduler without a restart, and reversed the same way.
func TestSchedulerPauseSuppressesDispatchUntilResumed(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Parallel()
	}

	tmpDir := t.TempDir()
	dagsDir := filepath.Join(tmpDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o755))

	const dagName = "scheduler-pause-dispatch"
	dagSpec := "name: " + dagName + "\n" +
		"schedule: \"* * * * *\"\n" +
		"steps:\n" +
		"  - name: step\n" +
		"    command: echo \"hello\"\n"
	require.NoError(t, fileutil.WriteFileAtomic(filepath.Join(dagsDir, dagName+".yaml"), []byte(dagSpec), 0o644))

	th := test.SetupScheduler(t, test.WithDAGsDir(dagsDir))
	require.NoError(t, th.PauseStore.Set(th.Context, true, "admin", "maintenance"))

	// The scheduler clock holds a second before the paused slot until the DAG
	// is registered, and runs from the slot once released. Nothing is due
	// between the paused slot and the next one, so once the pause is checked
	// at the paused slot, the clock skips to a few seconds before the next
	// slot. The skip comes within the paused tick, before that tick sets the
	// timer for the next slot.
	pausedSlot := time.Date(2026, 4, 27, 10, 1, 0, 0, time.UTC)
	resumeAt := pausedSlot.Add(time.Minute - 3*time.Second)
	var releasedAt, skipped atomic.Int64 // releasedAt is in Unix nanoseconds; zero while held
	schedulerNow := func() time.Time {
		released := releasedAt.Load()
		if released == 0 {
			return pausedSlot.Add(-time.Second)
		}
		return pausedSlot.Add(time.Since(time.Unix(0, released)) + time.Duration(skipped.Load()))
	}

	observed := &observedPauseStore{PauseStore: th.PauseStore, now: schedulerNow, onCheck: func(now time.Time) {
		if gap := resumeAt.Add(-3 * time.Second).Sub(now); !now.Before(pausedSlot) && gap > 0 {
			skipped.CompareAndSwap(0, int64(gap))
		}
	}}
	th.PauseStore = observed

	sc, err := th.NewSchedulerInstance(t)
	require.NoError(t, err)
	sc.SetClock(schedulerNow)

	var dispatchCount atomic.Int32
	sc.SetDispatchFunc(func(_ context.Context, entry scheduler.DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
		if entry.DAG != nil && entry.DAG.Name == dagName {
			dispatchCount.Add(1)
		}
		return nil
	})

	ctx, cancel := context.WithCancel(th.Context)
	defer cancel()

	h := intgharness.New(t, th.Helper)
	probe := h.StartScheduler(ctx, sc, th.EntryReader)
	probe.RequireRunningWithSchedule(dagName, "* * * * *", 30*time.Second)
	releasedAt.Store(time.Now().UnixNano())

	// Wait until the resume time, which leaves the paused tick three seconds
	// to run after the skip. The gate does not depend on the pause mechanism:
	// a pause that is never checked does not skip the clock, so the gate waits
	// in real time and the paused slot shows up as a dispatch rather than as a
	// missing signal.
	probe.RequireEventually("expected a scheduled slot to elapse while paused", 90*time.Second, func() bool {
		return !schedulerNow().Before(resumeAt)
	})
	require.Zero(t, dispatchCount.Load(), "paused scheduler must not dispatch scheduled runs")
	require.True(t, observed.checkedAtOrAfter(pausedSlot),
		"planner must consult the pause flag at a scheduled slot")

	require.NoError(t, th.PauseStore.Set(th.Context, false, "", ""))

	probe.RequireEventually("expected dispatch after resume", 120*time.Second, func() bool {
		return dispatchCount.Load() > 0
	})

	probe.Stop(context.Background(), cancel, 5*time.Second)
}

// markedEntryReader hands the scheduler's planner the events of an entry
// reader and reports when the planner has taken an event of the DAG named
// marker. The planner applies each event before it takes the next, so by
// then it has applied every event sent before the marker's.
type markedEntryReader struct {
	scheduler.EntryReader
	marker string
	ctx    context.Context
	events chan scheduler.DAGChangeEvent
	taken  atomic.Bool
}

func newMarkedEntryReader(ctx context.Context, reader scheduler.EntryReader, marker string) *markedEntryReader {
	return &markedEntryReader{EntryReader: reader, marker: marker, ctx: ctx}
}

// Events forwards the reader's events one at a time, so each send ends only
// when the planner takes the event. The scheduler calls it once.
func (r *markedEntryReader) Events() <-chan scheduler.DAGChangeEvent {
	r.events = make(chan scheduler.DAGChangeEvent)
	source := r.EntryReader.Events()
	go func() {
		defer close(r.events)
		for {
			var event scheduler.DAGChangeEvent
			select {
			case received, ok := <-source:
				if !ok {
					return
				}
				event = received
			case <-r.ctx.Done():
				return
			}
			select {
			case r.events <- event:
			case <-r.ctx.Done():
				return
			}
			if event.DAG != nil && event.DAG.Name == r.marker {
				r.taken.Store(true)
			}
		}
	}()
	return r.events
}

func (r *markedEntryReader) markerTaken() bool {
	return r.taken.Load()
}

// A scheduled DAG reads its slot through the child DAG that it calls after a
// step that waits. The scheduler loads the DAG by itself, records the slot
// that the waiting run holds back, and the API counts the slot once the wait
// is over. The slots of an earlier wait count during the wait.
func TestMissedSlotsOfAWait(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Parallel()
	}

	dagsDir := filepath.Join(t.TempDir(), "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o755))
	for name, content := range map[string]string{
		"report.yaml": `schedule: "0 * * * *"
catchup_window: ""
steps:
  - id: wait
    run: echo ready
    wait_for: tcp://127.0.0.1:9
  - id: load
    depends: wait
    action: dag.run
    with: {dag: load}
`,
		"load.yaml": "steps:\n  - run: echo ${context.run.scheduled_at}\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dagsDir, name), []byte(content), 0o644))
	}
	th := test.SetupScheduler(t, test.WithDAGsDir(dagsDir))
	periods := store.NewPeriodStore(th.Backend.Collection(persis.CollectionSchedulerState), th.Backend.Collection(persis.CollectionSchedulerProcess), nil)

	slot := time.Now().Truncate(time.Hour)
	require.NoError(t, periods.AddWaiting(th.Context, "report", schedulerstate.Period{From: slot.Add(-4 * time.Hour), To: slot.Add(-3 * time.Hour)}))

	// The run is on a worker, so its status stands as written.
	dag, err := th.DAGRepository.GetDetails(th.Context, "report", persis.DAGLoadOptions{})
	require.NoError(t, err)
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, slot.Add(-time.Hour), "waiting", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	write := func(status ir.Status, wait ir.NodeStatus, waitingFor *ir.StepWait) {
		st := ir.InitialStatus(dag)
		st.DAGRunID, st.AttemptID, st.WorkerID, st.Status = "waiting", attempt.ID(), "worker-1", status
		st.Nodes[0].Status, st.Nodes[0].WaitingFor = wait, waitingFor
		require.NoError(t, attempt.Open(th.Context))
		require.NoError(t, attempt.Write(th.Context, st))
		require.NoError(t, attempt.Close(th.Context))
	}
	write(ir.Running, ir.NodeRunning, &ir.StepWait{Kind: ir.WaitService, Target: "127.0.0.1:9", Since: stringutil.FormatTime(slot.Add(-30 * time.Minute))})

	sc, err := th.NewSchedulerInstance(t, func(deps *scheduler.Dependencies) { deps.PeriodStore = periods })
	require.NoError(t, err)
	sc.SetClock(func() time.Time { return slot })
	ctx, cancel := context.WithCancel(th.Context)
	defer cancel()
	probe := intgharness.New(t, th.Helper).StartScheduler(ctx, sc, th.EntryReader)
	probe.RequireEventually("expected the scheduler to record the slot that the wait held back", 10*time.Second, func() bool {
		ended, _, err := periods.Ended(th.Context, "report")
		return err == nil && len(ended) == 2
	})
	probe.Stop(context.Background(), cancel, 5*time.Second)

	server := apiv1.New(th.DAGRepository, th.DAGRunRepository, th.QueueStore, th.ProcRepository, th.DAGRunMgr, th.Config, nil, th.ServiceRegistry, nil, nil, apiv1.WithPeriodStore(periods))
	missedSlots := func() *api.MissedSlots {
		t.Helper()
		resp, err := server.GetDAGMissedSlots(th.Context, api.GetDAGMissedSlotsRequestObject{FileName: "report"})
		require.NoError(t, err)
		return resp.(api.GetDAGMissedSlots200JSONResponse).MissedSlots
	}
	during := missedSlots()
	require.NotNil(t, during, "the earlier wait counts")
	require.Equal(t, 1, during.Slots)
	require.True(t, slot.Add(-3*time.Hour).Equal(during.Last), "last %s", during.Last)

	write(ir.Succeeded, ir.NodeSucceeded, nil)
	after := missedSlots()
	require.NotNil(t, after, "the wait is over")
	require.Equal(t, 2, after.Slots)
	require.True(t, slot.Equal(after.Last), "last %s", after.Last)
	require.Equal(t, []api.MissedSlotsReason{api.MissedSlotsReasonWaiting}, after.Reasons)
}
