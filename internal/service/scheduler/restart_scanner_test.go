// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

func TestDecideRestart(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	wait := 15 * time.Second
	finished := func(status ir.Status, ago time.Duration) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{
			DAGRunID:   "run-1",
			Status:     status,
			FinishedAt: now.Add(-ago).Format(time.RFC3339),
		}
	}

	tests := []struct {
		name        string
		latest      *ir.DAGRunStatus
		start       bool
		reason      string
		previousEnd time.Time
		stuck       bool
	}{
		{name: "FirstRun", latest: &ir.DAGRunStatus{}, start: true, reason: "first_run"},
		{
			name:   "WaitElapsed",
			latest: finished(ir.Failed, 20*time.Second),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-20 * time.Second),
		},
		{
			name:   "WaitJustElapsed",
			latest: finished(ir.Succeeded, wait+time.Second),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-wait - time.Second),
		},
		// The end is stored to the second, so the run may have ended up to a
		// second after it.
		{name: "WaitWithinTheEndSecond", latest: finished(ir.Succeeded, wait), reason: "waiting"},
		{name: "Waiting", latest: finished(ir.Failed, 5*time.Second), reason: "waiting"},
		{
			name:   "AfterOutage",
			latest: finished(ir.Failed, 3*time.Hour),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-3 * time.Hour),
		},
		{name: "Running", latest: finished(ir.Running, 0), reason: "run_active"},
		{name: "Queued", latest: finished(ir.Queued, 0), reason: "run_active"},
		{name: "WaitingApproval", latest: finished(ir.Waiting, 0), reason: "run_active"},
		{
			name:   "NotStarted",
			latest: &ir.DAGRunStatus{DAGRunID: "run-1", Status: ir.NotStarted, StartedAt: now.Add(-time.Minute).Format(time.RFC3339)},
			reason: "run_not_started",
		},
		// A run that does not start within the timeout may have nothing left to
		// start it.
		{
			name:   "LeftNotStarted",
			latest: &ir.DAGRunStatus{DAGRunID: "run-1", Status: ir.NotStarted, StartedAt: now.Add(-restartNotStartedTimeout).Format(time.RFC3339)},
			start:  true, reason: "run_never_started", stuck: true,
		},
		{
			name:   "NotStartedWithoutTime",
			latest: &ir.DAGRunStatus{DAGRunID: "run-1", Status: ir.NotStarted},
			start:  true, reason: "run_never_started", stuck: true,
		},
		{
			name:   "LeftQueued",
			latest: &ir.DAGRunStatus{DAGRunID: "run-1", Status: ir.Queued, CreatedAt: now.Add(-restartNotStartedTimeout).UnixMilli()},
			start:  true, reason: "run_never_started", stuck: true,
		},
		{
			name:   "Aborted",
			latest: finished(ir.Aborted, 20*time.Second),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-20 * time.Second),
		},
		{
			name:   "Rejected",
			latest: finished(ir.Rejected, 20*time.Second),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-20 * time.Second),
		},
		{
			name:   "PartiallySucceeded",
			latest: finished(ir.PartiallySucceeded, 20*time.Second),
			start:  true, reason: "previous_run_ended", previousEnd: now.Add(-20 * time.Second),
		},
		{
			name:   "EndUnknown",
			latest: &ir.DAGRunStatus{DAGRunID: "run-1", Status: ir.Failed},
			start:  true, reason: "previous_run_end_unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := decideRestart(wait, tt.latest, now)
			assert.Equal(t, tt.start, got.start)
			assert.Equal(t, tt.reason, got.reason)
			assert.True(t, tt.previousEnd.Equal(got.previousEnd), "previousEnd = %v, want %v", got.previousEnd, tt.previousEnd)
			assert.Equal(t, tt.stuck, got.stuck)
		})
	}
}

func TestGenerateRestartRunID(t *testing.T) {
	t.Parallel()

	ended := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

	id := GenerateRestartRunID("svc", "run-1", ended)
	assert.Equal(t, id, GenerateRestartRunID("svc", "run-1", ended), "same previous run, same ID")
	assert.NotEqual(t, id, GenerateRestartRunID("svc", "run-2", ended), "another previous run, another ID")
	assert.NotEqual(t, id, GenerateRestartRunID("other", "run-1", ended), "another DAG, another ID")
	assert.True(t, strings.HasPrefix(id, restartPrefix))
	assert.True(t, strings.HasSuffix(id, "20261013T120000"))
	assert.LessOrEqual(t, len(id), maxRunIDLen)

	first := GenerateRestartRunID("svc", "", time.Time{})
	assert.Equal(t, first, GenerateRestartRunID("svc", "", time.Time{}), "the first run has a stable ID")
	assert.NotEqual(t, first, GenerateRestartRunID("other", "", time.Time{}))
	assert.Equal(t, len(restartPrefix)+hashLen, len(first), "no time part without a previous end")
}

// restartHarness drives a RestartScanner with in-memory fakes.
type restartHarness struct {
	t          *testing.T
	ctx        context.Context
	logs       *syncBuffer
	now        time.Time
	entries    []DAGEntry
	suspended  map[string]bool
	running    bool
	onWorker   bool
	queued     bool
	dispatched bool
	latest     ir.DAGRunStatus
	latestErr  error
	recent     []ir.DAGRunStatus
	recentErr  error
	stopped    map[string]bool
	stopErr    error
	stopChecks int
	reads      int
	queueReads int
	latestRead int
	recentRead int
	order      []string
	failWith   error
	enqueued   []enqueuedRun
	failed     []string
	scanner    *RestartScanner
}

type enqueuedRun struct {
	dag         string
	runID       string
	triggerType ir.TriggerType
}

func newRestartHarness(t *testing.T, dags ...*ir.DAG) *restartHarness {
	t.Helper()
	logs := &syncBuffer{buf: new(bytes.Buffer)}
	h := &restartHarness{
		t:    t,
		logs: logs,
		ctx: logger.WithFixedLogger(t.Context(), logger.NewLogger(
			logger.WithDebug(), logger.WithFormat("text"), logger.WithWriter(logs),
		)),
		now:       time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC),
		suspended: map[string]bool{},
		stopped:   map[string]bool{},
	}
	for _, dag := range dags {
		h.entries = append(h.entries, DAGEntry{DefinitionID: dag.Name, DAG: dag})
	}
	h.scanner = NewRestartScanner(RestartScannerConfig{
		Entries: func() []DAGEntry { return h.entries },
		IsSuspended: func(_ context.Context, name string) (bool, error) {
			h.reads++
			return h.suspended[name], nil
		},
		IsRunning: func(context.Context, *ir.DAG) (bool, error) {
			h.reads++
			return h.running, nil
		},
		HasDistributedRun: func(context.Context, *ir.DAG) (bool, error) {
			h.reads++
			return h.onWorker, nil
		},
		IsQueued: func(context.Context, *ir.DAG) (bool, error) {
			h.reads++
			h.queueReads++
			return h.queued, nil
		},
		GetLatestStatus: func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
			h.reads++
			h.latestRead++
			return h.latest, h.latestErr
		},
		RecentRuns: func(context.Context, *ir.DAG) ([]ir.DAGRunStatus, error) {
			h.recentRead++
			return h.recent, h.recentErr
		},
		IsStopRequested: func(_ context.Context, _ *ir.DAG, runID string) (bool, error) {
			h.stopChecks++
			return h.stopped[runID], h.stopErr
		},
		IsDispatchPending: func(context.Context, *ir.DAGRunStatus) (bool, error) {
			h.reads++
			return h.dispatched, nil
		},
		// The store fails the run only while it is the latest attempt with the
		// status the scanner read.
		FailStuckRun: func(_ context.Context, _ *ir.DAG, status *ir.DAGRunStatus, at time.Time) error {
			if h.latest.AttemptID == status.AttemptID && h.latest.Status == status.Status {
				h.failed = append(h.failed, status.DAGRunID)
				h.latest.Status = ir.Failed
				h.latest.FinishedAt = at.Format(time.RFC3339)
			}
			return nil
		},
		Enqueue: func(_ context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, _ time.Time, _ string) error {
			if h.failWith != nil {
				return h.failWith
			}
			h.enqueued = append(h.enqueued, enqueuedRun{dag: entry.DAG.Name, runID: runID, triggerType: triggerType})
			h.order = append(h.order, "enqueue")
			return nil
		},
		Clock: func() time.Time { return h.now },
	})
	return h
}

// withEvents gives the scanner an event store whose reads return the events
// added since the previous read.
func (h *restartHarness) withEvents() *fakeRunEvents {
	events := &fakeRunEvents{}
	h.scanner.events = events
	return events
}

// withHistory gives the scanner a run history on a fake store. The store notes
// each sample in the order of the harness, with each queued run.
func (h *restartHarness) withHistory() *fakeHistoryStore {
	store := &fakeHistoryStore{order: &h.order}
	h.scanner.cfg.History = store.history(func() time.Time { return h.now })
	return store
}

type fakeRunEvents struct {
	pending []*eventstore.Event
	headErr error
	// reads counts the reads of the store, heads included.
	reads int
	// onRead, when set, runs at each read.
	onRead func()
}

func (f *fakeRunEvents) add(dagName string, status ir.Status) {
	f.pending = append(f.pending, &eventstore.Event{DAGName: dagName, Status: status.String()})
}

// DAGRunHeadCursor skips the events added before it, as the head of the
// store does.
func (f *fakeRunEvents) DAGRunHeadCursor(context.Context) (eventstore.DAGRunCursor, error) {
	f.reads++
	if f.headErr == nil {
		f.pending = nil
	}
	return eventstore.DAGRunCursor{}, f.headErr
}

func (f *fakeRunEvents) ReadDAGRunEvents(context.Context, eventstore.DAGRunCursor) ([]*eventstore.Event, eventstore.DAGRunCursor, error) {
	f.reads++
	if f.onRead != nil {
		f.onRead()
	}
	events := f.pending
	f.pending = nil
	return events, eventstore.DAGRunCursor{}, nil
}

func (h *restartHarness) scan() {
	h.t.Helper()
	h.scanner.scan(h.ctx)
}

func (h *restartHarness) endRun(status ir.Status, ago time.Duration) {
	h.latest = ir.DAGRunStatus{
		DAGRunID:   "run-1",
		AttemptID:  "attempt-1",
		Status:     status,
		FinishedAt: h.now.Add(-ago).Format(time.RFC3339),
	}
}

// waitBeforeRestart ends runID with status after it ran for ran, then scans
// second by second and reports how long after the end the next run is queued.
func (h *restartHarness) waitBeforeRestart(runID string, status ir.Status, ran time.Duration) time.Duration {
	h.t.Helper()
	h.latest = ir.DAGRunStatus{
		DAGRunID:   runID,
		AttemptID:  runID,
		Status:     status,
		StartedAt:  h.now.Add(-ran).Format(time.RFC3339),
		FinishedAt: h.now.Format(time.RFC3339),
	}
	ended, queued := h.now, len(h.enqueued)
	for len(h.enqueued) == queued {
		require.Less(h.t, h.now.Sub(ended), time.Hour, "no restart within an hour")
		h.now = h.now.Add(time.Second)
		h.scan()
	}
	return h.now.Sub(ended)
}

func (h *restartHarness) logged(msg string) int {
	return strings.Count(h.logs.String(), msg)
}

type fakeBackoffStore struct {
	saved map[string]schedulerstate.RestartBackoff
	saves int
	err   error
}

func (f *fakeBackoffStore) Load(context.Context) (map[string]schedulerstate.RestartBackoff, error) {
	return f.saved, nil
}

func (f *fakeBackoffStore) Save(_ context.Context, backoff map[string]schedulerstate.RestartBackoff) error {
	f.saves++
	if f.err != nil {
		return f.err
	}
	f.saved = backoff
	return nil
}

func serviceDAG(name string, policy ir.RestartPolicy) *ir.DAG {
	return &ir.DAG{Name: name, RestartPolicy: policy, RestartWait: 10 * time.Second}
}

func TestRestartScanner(t *testing.T) {
	t.Parallel()

	t.Run("FirstRun", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.scan()
		require.Len(t, h.enqueued, 1)
		assert.Equal(t, enqueuedRun{
			dag:         "svc",
			runID:       GenerateRestartRunID("svc", "", time.Time{}),
			triggerType: ir.TriggerTypeRestart,
		}, h.enqueued[0])
	})

	t.Run("Wait", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.endRun(ir.Failed, 4*time.Second)
		h.scan()
		assert.Empty(t, h.enqueued, "the wait has not elapsed")
		assert.Contains(t, h.logs.String(), "reason=waiting")

		h.now = h.now.Add(7 * time.Second)
		h.scan()
		require.Len(t, h.enqueued, 1)
		assert.Equal(t, GenerateRestartRunID("svc", "run-1", h.now.Add(-11*time.Second)), h.enqueued[0].runID)
	})

	t.Run("Succeeded", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.endRun(ir.Succeeded, time.Minute)
		h.scan()
		assert.Len(t, h.enqueued, 1)
	})

	// The next run of a DAG that waits out restart_wait_sec cannot become due
	// before the wait ends, so the scanner reads no store until then.
	t.Run("NoReadsWhileWaiting", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.endRun(ir.Failed, 0)
		h.scan()
		reads := h.reads
		for range 10 {
			h.now = h.now.Add(time.Second)
			h.scan()
		}
		assert.Equal(t, reads, h.reads)
		assert.Empty(t, h.enqueued)

		h.now = h.now.Add(time.Second)
		h.scan()
		assert.Len(t, h.enqueued, 1)
	})

	t.Run("EditedWaitApplies", func(t *testing.T) {
		t.Parallel()
		dag := serviceDAG("svc", ir.RestartPolicyAlways)
		h := newRestartHarness(t, dag)
		h.endRun(ir.Failed, 0)
		h.scan()

		dag.RestartWait = 2 * time.Second
		h.now = h.now.Add(3 * time.Second)
		h.scan()
		assert.Len(t, h.enqueued, 1, "a shorter wait applies before the old one ends")
	})

	// A DAG that keeps failing soon after it starts must not restart every
	// restart_wait_sec forever: each such run in a row doubles the wait.
	t.Run("Backoff", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		// The end is stored to the second, so a wait of 10s queues the next run
		// 11s after the end.
		assert.Equal(t, 11*time.Second, h.waitBeforeRestart("run-1", ir.Failed, 2*time.Second))
		assert.Equal(t, 21*time.Second, h.waitBeforeRestart("run-2", ir.Failed, 2*time.Second))
		assert.Equal(t, 41*time.Second, h.waitBeforeRestart("run-3", ir.Failed, 2*time.Second))
		assert.Equal(t, 2, h.logged("keeps failing soon after it starts"))

		assert.Equal(t, 11*time.Second, h.waitBeforeRestart("run-4", ir.Succeeded, time.Second), "a success resets the wait")
		assert.Equal(t, 11*time.Second, h.waitBeforeRestart("run-5", ir.Failed, 2*time.Second))
		assert.Equal(t, 21*time.Second, h.waitBeforeRestart("run-6", ir.Failed, 2*time.Second))
		assert.Equal(t, 11*time.Second, h.waitBeforeRestart("run-7", ir.Failed, time.Minute), "a long run resets the wait")
	})

	// The count lives only in the scheduler, and a run history can be too short
	// to rebuild it. What the scheduler shares must predict its own wait.
	t.Run("SharedBackoffPredictsTheRestart", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		store := &fakeBackoffStore{}
		h.scanner.cfg.BackoffStore = store

		for i, status := range []ir.Status{ir.Failed, ir.Failed, ir.Failed, ir.Succeeded, ir.Failed} {
			end := h.now
			runID := fmt.Sprintf("run-%d", i)
			ran := 2 * time.Second
			predicted, ok := NextRestart(10*time.Second, &ir.DAGRunStatus{
				DAGRunID:   runID,
				Status:     status,
				StartedAt:  end.Add(-ran).Format(time.RFC3339),
				FinishedAt: end.Format(time.RFC3339),
			}, store.saved["svc"])
			require.True(t, ok)

			waited := h.waitBeforeRestart(runID, status, ran)
			assert.Equal(t, waited, predicted.Sub(end), "run %d", i)
		}
	})

	t.Run("SharesOnlyFailuresAndOnlyWhenTheyChange", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		store := &fakeBackoffStore{}
		h.scanner.cfg.BackoffStore = store

		h.waitBeforeRestart("run-1", ir.Succeeded, time.Second)
		h.waitBeforeRestart("run-2", ir.Succeeded, time.Second)
		assert.Equal(t, 1, store.saves, "only the first scan writes while no run fails")
		assert.Empty(t, store.saved)

		h.waitBeforeRestart("run-3", ir.Failed, time.Second)
		assert.Equal(t, schedulerstate.RestartBackoff{RunID: "run-3", Failures: 1}, store.saved["svc"])
		assert.Equal(t, 2, store.saves)

		h.waitBeforeRestart("run-4", ir.Succeeded, time.Second)
		assert.NotContains(t, store.saved, "svc", "a success clears the backoff")
		assert.Equal(t, 3, store.saves)
	})

	// The count of a previous scheduler no longer holds: this one counts anew.
	t.Run("ReplacesTheBackoffOfAPreviousScheduler", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		store := &fakeBackoffStore{saved: map[string]schedulerstate.RestartBackoff{
			"svc": {RunID: "old", Failures: 5},
		}}
		h.scanner.cfg.BackoffStore = store

		h.scan()

		assert.Empty(t, store.saved)
	})

	t.Run("RetriesAFailedShare", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		store := &fakeBackoffStore{err: errors.New("disk full")}
		h.scanner.cfg.BackoffStore = store

		h.scan()
		assert.Equal(t, 1, store.saves)
		assert.Equal(t, 1, h.logged("failed to share the restart backoff"))

		store.err = nil
		h.scan()
		assert.Equal(t, 2, store.saves)
		h.scan()
		assert.Equal(t, 2, store.saves, "a saved backoff is not written again")
	})

	t.Run("BackoffLimit", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		var waited time.Duration
		for i := range 8 {
			waited = h.waitBeforeRestart(fmt.Sprintf("run-%d", i), ir.Failed, time.Second)
		}
		assert.Equal(t, restartBackoffMaxWait+time.Second, waited)

		long := serviceDAG("slow", ir.RestartPolicyAlways)
		long.RestartWait = 10 * time.Minute
		h = newRestartHarness(t, long)
		h.waitBeforeRestart("run-1", ir.Failed, time.Second)
		assert.Equal(t, long.RestartWait+time.Second, h.waitBeforeRestart("run-2", ir.Failed, time.Second),
			"a wait above the limit does not grow")
	})

	t.Run("Busy", func(t *testing.T) {
		t.Parallel()
		for name, setup := range map[string]func(*restartHarness){
			"LiveProcess": func(h *restartHarness) { h.running = true },
			// A run on a worker leaves no local process, and an older one can
			// outlive the latest run.
			"RunOnWorker": func(h *restartHarness) {
				h.endRun(ir.Succeeded, time.Hour)
				h.onWorker = true
			},
			"QueuedItem": func(h *restartHarness) { h.queued = true },
			"ActiveRun":  func(h *restartHarness) { h.endRun(ir.Running, 0) },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
				setup(h)
				h.scan()
				assert.Empty(t, h.enqueued)
				assert.Equal(t, 1, h.logged("Not restarting DAG"))
			})
		}
	})

	// A queued run that nothing will start, such as one whose queue item was
	// never written, is failed, and the DAG restarts after it.
	t.Run("LostQueuedRun", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.latest = ir.DAGRunStatus{
			DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Queued,
			CreatedAt: h.now.UnixMilli(),
		}
		h.scan()
		assert.Empty(t, h.failed, "a run is not failed within the timeout")

		h.now = h.now.Add(restartNotStartedTimeout)
		h.scan()
		require.Equal(t, []string{"run-1"}, h.failed)
		assert.Empty(t, h.enqueued, "the failed run is followed after the wait")
		failedAt := h.now

		h.now = h.now.Add(11 * time.Second)
		h.scan()
		require.Len(t, h.enqueued, 1)
		assert.Equal(t, GenerateRestartRunID("svc", "run-1", failedAt), h.enqueued[0].runID)
	})

	// A run that has not started yet is left alone while anything can still
	// start it.
	t.Run("StuckRunBusy", func(t *testing.T) {
		t.Parallel()
		for name, setup := range map[string]func(*restartHarness){
			"LiveProcess":     func(h *restartHarness) { h.running = true },
			"RunOnWorker":     func(h *restartHarness) { h.onWorker = true },
			"QueuedItem":      func(h *restartHarness) { h.queued = true },
			"WaitsForAWorker": func(h *restartHarness) { h.dispatched = true },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
				h.latest = ir.DAGRunStatus{
					DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Queued,
					CreatedAt: h.now.Add(-restartNotStartedTimeout).UnixMilli(),
				}
				setup(h)
				h.scan()
				assert.Empty(t, h.failed)
				assert.Empty(t, h.enqueued)
			})
		}
	})

	// A queue is read item by item, so it is read only for a DAG about to
	// restart.
	t.Run("QueueReadOnlyBeforeRestart", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.endRun(ir.Running, 0)
		h.scan()
		h.endRun(ir.Failed, 0)
		h.scan()
		assert.Zero(t, h.queueReads)

		h.now = h.now.Add(11 * time.Second)
		h.scan()
		assert.Equal(t, 1, h.queueReads)
		assert.Len(t, h.enqueued, 1)
	})

	// With events, a DAG whose run is active is read again only once an event
	// says the run ended.
	t.Run("EventWakesDAG", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		events := h.withEvents()
		h.endRun(ir.Running, 0)
		h.scan()
		reads := h.reads
		for range 5 {
			h.now = h.now.Add(time.Second)
			events.add("svc", ir.Running)
			h.scan()
		}
		assert.Equal(t, reads, h.reads, "an active run is not read again")

		h.endRun(ir.Failed, 0)
		events.add("other", ir.Failed)
		events.add("svc", ir.Failed)
		h.scan()
		assert.Greater(t, h.reads, reads, "the end of the run is read")
		assert.Empty(t, h.enqueued)

		h.now = h.now.Add(11 * time.Second)
		h.scan()
		assert.Len(t, h.enqueued, 1)
	})

	// Events can be lost, so a DAG whose run is active is read again after a
	// while anyway.
	t.Run("LostEvent", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.withEvents()
		h.endRun(ir.Running, 0)
		h.scan()
		h.endRun(ir.Failed, 0)

		h.now = h.now.Add(restartReconcileInterval - time.Second)
		h.scan()
		assert.Empty(t, h.enqueued)

		h.now = h.now.Add(time.Second)
		h.scan()
		assert.Len(t, h.enqueued, 1)
	})

	t.Run("EventsUnavailable", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.withEvents().headErr = errors.New("event store unreadable")
		h.endRun(ir.Running, 0)
		h.scan()
		h.endRun(ir.Failed, time.Minute)
		h.now = h.now.Add(time.Second)
		h.scan()
		assert.Len(t, h.enqueued, 1, "every scan checks the DAG")
		assert.Equal(t, 1, h.logged("failed to read DAG-run events"), "errors are throttled")
	})

	t.Run("Suspended", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.suspended["svc"] = true
		h.scan()
		assert.Empty(t, h.enqueued)

		h.suspended["svc"] = false
		h.scan()
		assert.Len(t, h.enqueued, 1, "resuming restarts the DAG")
	})

	t.Run("UnlessStopped", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			name      string
			policy    ir.RestartPolicy
			status    ir.Status
			stopped   bool
			restarted bool
		}{
			{"StoppedRunStaysStopped", ir.RestartPolicyUnlessStopped, ir.Aborted, true, false},
			{"OtherAbortRestarts", ir.RestartPolicyUnlessStopped, ir.Aborted, false, true},
			// A stopped distributed run whose worker is gone ends as failed.
			{"StoppedFailedRunStaysStopped", ir.RestartPolicyUnlessStopped, ir.Failed, true, false},
			{"FailedRunRestarts", ir.RestartPolicyUnlessStopped, ir.Failed, false, true},
			{"AlwaysIgnoresStops", ir.RestartPolicyAlways, ir.Aborted, true, true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				h := newRestartHarness(t, serviceDAG("svc", tt.policy))
				h.endRun(tt.status, time.Hour)
				h.stopped["run-1"] = tt.stopped
				h.scan()
				assert.Equal(t, tt.restarted, len(h.enqueued) == 1)
			})
		}
	})

	// A manual start can put a run next to another; the older one can end last.
	t.Run("RunThatEndedLast", func(t *testing.T) {
		t.Parallel()

		const (
			newer = "run-newer"
			older = "run-older"
		)
		overlap := func(h *restartHarness, newerEnd, olderEnd time.Duration) {
			h.latest = ir.DAGRunStatus{DAGRunID: newer, AttemptID: "attempt-newer", Status: ir.Aborted, FinishedAt: h.now.Add(-newerEnd).Format(time.RFC3339)}
			h.recent = []ir.DAGRunStatus{
				h.latest,
				{DAGRunID: older, AttemptID: "attempt-older", Status: ir.Succeeded, FinishedAt: h.now.Add(-olderEnd).Format(time.RFC3339)},
			}
			h.stopped[newer] = true
		}

		t.Run("StoppedRunEndedFirst", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
			overlap(h, time.Hour, time.Minute)
			h.scan()
			require.Len(t, h.enqueued, 1)
			assert.Equal(t, GenerateRestartRunID("svc", older, h.now.Add(-time.Minute)), h.enqueued[0].runID)
		})

		t.Run("StoppedRunEndedLast", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
			overlap(h, time.Minute, time.Hour)
			h.scan()
			assert.Empty(t, h.enqueued)
		})

		t.Run("EndedInTheSameSecond", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
			overlap(h, time.Minute, time.Minute)
			h.scan()
			require.Len(t, h.enqueued, 1)
			assert.Equal(t, GenerateRestartRunID("svc", older, h.now.Add(-time.Minute)), h.enqueued[0].runID)
		})

		t.Run("WaitFollowsIt", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
			overlap(h, time.Hour, time.Second)
			h.scan()
			assert.Empty(t, h.enqueued)

			h.now = h.now.Add(10 * time.Second)
			h.scan()
			assert.Len(t, h.enqueued, 1)
		})

		t.Run("OlderRunStillActive", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
			overlap(h, time.Hour, time.Minute)
			h.recent[1].Status = ir.Running
			h.scan()
			require.Len(t, h.enqueued, 1)
			assert.Equal(t, GenerateRestartRunID("svc", newer, h.now.Add(-time.Hour)), h.enqueued[0].runID)
		})

		t.Run("ReadFails", func(t *testing.T) {
			t.Parallel()
			h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
			overlap(h, time.Hour, time.Minute)
			h.recentErr = errors.New("disk failure")
			h.scan()
			assert.Empty(t, h.enqueued)
			assert.Equal(t, 1, h.logged("Restart scanner failed to process DAG"))
		})
	})

	t.Run("StopIsCheckedOnce", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
		h.endRun(ir.Aborted, time.Hour)
		h.stopped["run-1"] = true
		h.scan()
		h.scan()
		h.scan()
		assert.Empty(t, h.enqueued)
		assert.Equal(t, 1, h.stopChecks, "a stopped run is remembered")

		h.entries = nil
		h.scan()
		h.entries = []DAGEntry{{DefinitionID: "svc", DAG: serviceDAG("svc", ir.RestartPolicyUnlessStopped)}}
		h.scan()
		assert.Equal(t, 2, h.stopChecks, "a DAG that left the scheduler is forgotten")
	})

	t.Run("NewAttemptOfAStoppedRun", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
		h.endRun(ir.Aborted, time.Hour)
		h.stopped["run-1"] = true
		h.scan()
		assert.Empty(t, h.enqueued)

		// A retry of the run adds an attempt, which ends aborted without a stop.
		h.latest.AttemptID = "attempt-2"
		h.stopped["run-1"] = false
		h.scan()
		assert.Len(t, h.enqueued, 1, "the stop of an earlier attempt does not hold")
	})

	t.Run("StopCheckFails", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyUnlessStopped))
		h.endRun(ir.Aborted, time.Hour)
		h.stopErr = errors.New("store unavailable")
		h.scan()
		assert.Empty(t, h.enqueued, "a run that may have been stopped is not restarted")
		assert.Equal(t, 1, h.logged("Restart scanner failed to process DAG"))
	})

	t.Run("LatestStatusFails", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.latestErr = errors.New("status unreadable")
		h.scan()
		assert.Empty(t, h.enqueued, "an unreadable latest run is not taken for no run")
		assert.Equal(t, 1, h.logged("Restart scanner failed to process DAG"))
	})

	t.Run("NoPolicy", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("plain", ir.RestartPolicyNo), serviceDAG("svc", ir.RestartPolicyAlways))
		h.entries = append(h.entries, DAGEntry{})
		h.scan()
		require.Len(t, h.enqueued, 1)
		assert.Equal(t, "svc", h.enqueued[0].dag)
	})

	t.Run("EnqueueFails", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.failWith = errors.New("disk full")
		h.scan()
		h.now = h.now.Add(time.Second)
		h.scan()
		assert.Empty(t, h.enqueued)
		assert.Equal(t, 1, h.logged("Restart scanner failed to process DAG"), "errors are throttled")
		assert.Zero(t, h.logged("Restarting DAG"), "a restart that failed is not logged as one")

		h.now = h.now.Add(restartErrorLogInterval)
		h.scan()
		assert.Equal(t, 2, h.logged("Restart scanner failed to process DAG"))

		h.failWith = nil
		h.scan()
		assert.Len(t, h.enqueued, 1, "the next scan tries again")
		assert.Equal(t, 1, h.logged("Restarting DAG"))
	})

	// Restarts go through queues, so with queues disabled the DAG never runs:
	// an error that keeps being logged, not a warning logged once.
	t.Run("QueuesDisabled", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
		h.scanner.cfg.Enqueue = nil
		h.scan()
		h.scan()
		assert.Empty(t, h.enqueued)
		assert.Equal(t, 1, h.logged("queues are disabled"), "errors are throttled")

		h.now = h.now.Add(restartErrorLogInterval)
		h.scan()
		assert.Equal(t, 2, h.logged("queues are disabled"))
		assert.Equal(t, 2, h.logged("level=ERROR"))
	})
}

// The scanner reports each run end it reads, of any DAG, so the backfill
// dispatcher can follow run ends without reading the events itself. It
// reports them with no DAG that has a restart policy, which is how a
// scheduler that runs only backfills sees them.
func TestRestartScannerReportsRunEnds(t *testing.T) {
	t.Parallel()
	h := newRestartHarness(t)
	events := h.withEvents()
	var ended []string
	h.scanner.onRunEnd = func(dagName string) { ended = append(ended, dagName) }
	h.scanner.followed = func() []string { return []string{"etl"} }
	h.scan()
	ended = nil

	events.add("etl", ir.Running)
	events.add("etl", ir.Succeeded)
	events.add("report", ir.Failed)
	events.add("etl", ir.Queued)
	h.scan()
	assert.Equal(t, []string{"etl", "report"}, ended)
}

// The scanner reads no event while no DAG has a restart policy and no
// backfill follows run ends. Once a backfill does, also one of a DAG whose
// file does not load, it starts at the head of the event store, and reports
// each followed DAG once in place of the run ends of the idle time.
func TestRestartScannerIdlesWithoutWork(t *testing.T) {
	t.Parallel()
	h := newRestartHarness(t)
	events := h.withEvents()
	var ended, followed []string
	h.scanner.onRunEnd = func(dagName string) { ended = append(ended, dagName) }
	h.scanner.followed = func() []string { return followed }
	h.scan()
	h.scan()
	assert.Zero(t, events.reads)

	events.add("pinned", ir.Succeeded)
	followed = []string{"pinned"}
	h.scan()
	assert.Equal(t, []string{"pinned"}, ended)

	events.add("pinned", ir.Failed)
	h.scan()
	assert.Equal(t, []string{"pinned", "pinned"}, ended)

	followed = nil
	reads := events.reads
	h.scan()
	assert.Equal(t, reads, events.reads)

	// A DAG with a restart policy needs the events without a backfill.
	h.entries = append(h.entries, DAGEntry{DefinitionID: "svc", DAG: serviceDAG("svc", ir.RestartPolicyAlways)})
	h.scan()
	assert.Greater(t, events.reads, reads)
}

// A backfill that opens while the reads resume, before the head of the
// event store is taken, is woken with the others.
func TestRestartScannerWakesBackfillOpenedOnResume(t *testing.T) {
	t.Parallel()
	h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
	h.withEvents()
	var ended []string
	calls := 0
	h.scanner.onRunEnd = func(dagName string) { ended = append(ended, dagName) }
	h.scanner.followed = func() []string {
		calls++
		if calls == 1 {
			return nil
		}
		return []string{"etl"}
	}
	h.scan()
	assert.Equal(t, []string{"etl"}, ended)
}

// A DAG whose restart policy is removed while the events are read gets no
// run from the scan.
func TestRestartScannerReadsEntriesAfterEvents(t *testing.T) {
	t.Parallel()
	h := newRestartHarness(t, serviceDAG("svc", ir.RestartPolicyAlways))
	events := h.withEvents()
	h.endRun(ir.Running, 0)
	h.scan()
	h.endRun(ir.Succeeded, time.Hour)
	events.add("svc", ir.Succeeded)
	events.onRead = func() { h.entries = []DAGEntry{{DefinitionID: "svc", DAG: &ir.DAG{Name: "svc"}}} }
	h.now = h.now.Add(time.Second)
	h.scan()
	assert.Empty(t, h.enqueued)
}

func TestRestartIsSchedulerManaged(t *testing.T) {
	t.Parallel()
	assert.True(t, isSchedulerManagedTriggerType(ir.TriggerTypeRestart))
}

func TestRestartScannerHistory(t *testing.T) {
	t.Parallel()

	svc := func() *ir.DAG { return serviceDAG("svc", ir.RestartPolicyAlways) }

	// The retention applies when a run starts, so the sample of a run must exist
	// before the run that follows it is queued.
	t.Run("SampleBeforeEnqueue", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.latest = ir.DAGRunStatus{
			DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Failed,
			StartedAt:  h.now.Add(-30 * time.Second).Format(time.RFC3339),
			FinishedAt: h.now.Add(-20 * time.Second).Format(time.RFC3339),
		}
		h.scan()
		assert.Equal(t, []string{"sample:run-1", "enqueue"}, h.order)
		require.Len(t, store.samples, 1)
		assert.Equal(t, 1, store.samples[0].ExitCode)
		assert.Equal(t, 10*time.Second, store.samples[0].Duration)
	})

	t.Run("SuspendedDAG", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.suspended["svc"] = true
		h.endRun(ir.Succeeded, time.Minute)
		h.scan()
		assert.Empty(t, h.enqueued)
		assert.Len(t, store.samples, 1, "the last run of a suspended DAG records")
	})

	t.Run("QueuesDisabled", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.scanner.cfg.Enqueue = nil
		h.endRun(ir.Succeeded, time.Minute)
		h.scan()
		assert.Len(t, store.samples, 1)
	})

	// With hist_retention_runs: 1, the repository holds the latest run only.
	t.Run("EveryRunRecords", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		var want []string
		for i := range 5 {
			id := fmt.Sprintf("run-%d", i)
			want = append(want, id)
			h.waitBeforeRestart(id, ir.Succeeded, time.Second)
			h.recent = []ir.DAGRunStatus{h.latest}
		}
		assert.Equal(t, want, runIDs(store.samples))
		assert.Len(t, h.enqueued, 5)
	})

	t.Run("HistoryErrorKeepsRestart", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		store.openErr = errors.New("disk full")
		h.waitBeforeRestart("run-1", ir.Succeeded, time.Second)
		h.waitBeforeRestart("run-2", ir.Succeeded, time.Second)
		assert.Len(t, h.enqueued, 2, "the DAG restarts as usual")
		assert.Empty(t, store.samples)
		assert.Equal(t, 1, store.opens, "the store opens again later, not at each scan")
		assert.Equal(t, 1, h.logged("Run history is not recorded"), "one log in 30 s")
	})

	// A failed read of the recent runs leaves the status unobserved, so the
	// next scan records the run.
	t.Run("RecentReadErrorObservesLater", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.endRun(ir.Failed, time.Minute)
		h.recentErr = errors.New("disk failure")
		h.scan()
		assert.Empty(t, store.samples, "nothing is recorded from a failed read")
		h.recentErr = nil
		h.recent = []ir.DAGRunStatus{h.latest}
		h.scan()
		assert.Len(t, store.samples, 1, "the next scan records the run")
	})

	// A store that fails to open leaves the status unobserved. The status of a
	// suspended DAG does not change, so only the retry records its run.
	t.Run("OpenErrorObservesLater", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.suspended["svc"] = true
		h.endRun(ir.Succeeded, time.Minute)
		h.recent = []ir.DAGRunStatus{h.latest}
		store.openErr = errors.New("disk full")
		h.scan()
		assert.Empty(t, store.samples)

		store.openErr = nil
		h.now = h.now.Add(historyOpenRetry)
		h.scan()
		assert.Len(t, store.samples, 1, "the run records once the store opens")
	})

	// An unchanged latest status costs no more than the scan did before.
	t.Run("NoExtraReads", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.endRun(ir.Failed, time.Minute)
		h.recent = []ir.DAGRunStatus{h.latest}
		for range 5 {
			h.scan()
		}
		assert.Equal(t, 1, store.dirCalls, "History sees the status once")
		assert.Equal(t, 5, h.recentRead, "the recent runs are read once for each scan")
		assert.Len(t, store.samples, 1)

		h.endRun(ir.Failed, time.Minute)
		h.latest.AttemptID = "attempt-2"
		h.scan()
		assert.Equal(t, 2, store.dirCalls, "a new attempt is seen")
		assert.Len(t, store.samples, 2)
	})

	t.Run("ActiveRunOpensOnce", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.latest = ir.DAGRunStatus{DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Running}
		for range 3 {
			h.scan()
		}
		assert.Equal(t, 1, store.opens, "the first sight of a DAG opens and imports")
		assert.Equal(t, 1, store.dirCalls)
		assert.Zero(t, h.recentRead)

		h.latest.Status = ir.Succeeded
		h.latest.FinishedAt = h.now.Format(time.RFC3339)
		h.scan()
		assert.Len(t, store.samples, 1)
	})

	t.Run("OverlappingRun", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		older := ir.DAGRunStatus{
			DAGRunID: "hand", AttemptID: "hand-1", Status: ir.Succeeded,
			StartedAt: h.now.Add(-time.Minute).Format(time.RFC3339), FinishedAt: h.now.Add(-30 * time.Second).Format(time.RFC3339),
		}
		h.endRun(ir.Succeeded, time.Minute)
		h.recent = []ir.DAGRunStatus{h.latest, older}
		h.scan()
		assert.ElementsMatch(t, []string{"run-1", "hand"}, runIDs(store.samples))
	})

	// An older run can outlive the latest one. Once it ends, the scanner follows
	// it, so its sample comes before the next run is queued.
	t.Run("OlderRunEndsLast", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		older := ir.DAGRunStatus{
			DAGRunID: "hand", AttemptID: "hand-1", Status: ir.Running,
			StartedAt: h.now.Add(-time.Hour).Format(time.RFC3339),
		}
		h.endRun(ir.Succeeded, time.Minute)
		h.recent = []ir.DAGRunStatus{h.latest, older}
		h.running = true
		h.scan()

		older.Status, older.FinishedAt = ir.Succeeded, h.now.Format(time.RFC3339)
		h.recent = []ir.DAGRunStatus{h.latest, older}
		h.running = false
		for ended := h.now; len(h.enqueued) == 0; {
			require.Less(t, h.now.Sub(ended), time.Minute, "no restart within a minute")
			h.now = h.now.Add(time.Second)
			h.scan()
		}
		assert.Equal(t, []string{"sample:run-1", "sample:hand", "enqueue"}, h.order)
		assert.Equal(t, []string{"run-1", "hand"}, runIDs(store.samples))
	})

	// The coordinator writes the status of a run on a worker to the same store
	// as a local run, and the worker records no sample. The scanner records it
	// from that status, before the next run is queued.
	t.Run("RunOnWorker", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.latest = ir.DAGRunStatus{
			DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Running, WorkerID: "worker-1",
			StartedAt: h.now.Add(-time.Minute).Format(time.RFC3339),
		}
		h.onWorker = true
		h.scan()
		assert.Empty(t, store.samples, "a run in progress has no sample")

		// The lease of the worker stays live for a while after the run ends.
		h.latest.Status, h.latest.FinishedAt = ir.Succeeded, h.now.Format(time.RFC3339)
		h.scan()
		assert.Len(t, store.samples, 1, "the sample does not wait for the lease")
		assert.Empty(t, h.enqueued)

		h.onWorker = false
		for ended := h.now; len(h.enqueued) == 0; {
			require.Less(t, h.now.Sub(ended), time.Minute, "no restart within a minute")
			h.now = h.now.Add(time.Second)
			h.scan()
		}
		assert.Equal(t, []string{"sample:run-1", "enqueue"}, h.order)
		require.Len(t, store.samples, 1)
		assert.Equal(t, time.Minute, store.samples[0].Duration)
	})

	// A suspended DAG reads its status again only when a run ends, or after the
	// reconcile interval.
	t.Run("SuspendedReads", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		events := h.withEvents()
		h.suspended["svc"] = true
		h.latest = ir.DAGRunStatus{DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Running}
		h.scan()
		for range 10 {
			h.now = h.now.Add(time.Second)
			h.scan()
		}
		assert.Equal(t, 1, h.latestRead)

		h.endRun(ir.Succeeded, 0)
		events.add("svc", ir.Succeeded)
		h.scan()
		assert.Equal(t, 2, h.latestRead)
		assert.Len(t, store.samples, 1)
	})

	// Without events, nothing tells when a run of a suspended DAG ends. Its
	// status is read on a short interval, not at each scan, and the sample still
	// comes within the 5 s of Spec 100.
	t.Run("SuspendedReadsWithoutEvents", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.suspended["svc"] = true
		h.latest = ir.DAGRunStatus{DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Running}
		h.scan()
		h.endRun(ir.Succeeded, 0)
		for range 5 {
			h.now = h.now.Add(time.Second)
			h.scan()
		}
		assert.Equal(t, 2, h.latestRead)
		assert.Len(t, store.samples, 1)
	})

	t.Run("ForgetsOthers", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		h.endRun(ir.Succeeded, time.Minute)
		h.scan()
		require.Zero(t, store.closes)
		h.entries = nil
		h.scan()
		assert.Equal(t, 1, store.closes, "a DAG that is not a service DAG closes its store")
	})

	t.Run("StartClosesStores", func(t *testing.T) {
		t.Parallel()
		h := newRestartHarness(t, svc())
		store := h.withHistory()
		ctx, cancel := context.WithCancel(h.ctx)
		enqueue := h.scanner.cfg.Enqueue
		h.scanner.cfg.Enqueue = func(ctx context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, at time.Time, params string) error {
			cancel()
			return enqueue(ctx, entry, runID, triggerType, at, params)
		}
		h.endRun(ir.Succeeded, time.Minute)
		h.scanner.Start(ctx)
		assert.Equal(t, 1, store.opens)
		assert.Equal(t, 1, store.closes, "Start closes the stores when it returns")
	})
}
