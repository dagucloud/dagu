// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// A failed run is retried at the scan after its event, with no full scan:
// its candidate file is gone, so only the event can lead the scanner to it.
func TestRetryScannerRetriesFailedRunAfterEvent(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	require.NoError(t, h.scanner.scan(h.ctx))

	status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
	h.dropCandidateFiles()
	h.events.add(status)
	h.expectRetry(status)
	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))

	h.queue.AssertExpectations(t)
	assert.Empty(t, h.scanner.awaiting, "a queued retry leaves the list")
}

// A run whose event is lost is retried at the next full scan.
func TestRetryScannerFullScanCoversLostEvent(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	require.NoError(t, h.scanner.scan(h.ctx))
	status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))

	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	h.queue.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)

	h.expectRetry(status)
	h.advance(retryFullScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	h.queue.AssertExpectations(t)
}

// A run that fails while a full scan lists the candidates, after the listing
// passed it, is retried after its event: the list that the full scan builds
// keeps the events recorded during the scan.
func TestRetryScannerKeepsEventDuringFullScan(t *testing.T) {
	t.Parallel()

	for name, scans := range map[string]int{"first full scan": 0, "later full scan": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetryListHarness(t)
			for range scans {
				require.NoError(t, h.scanner.scan(h.ctx))
				h.advance(retryFullScanInterval)
			}
			var status *ir.DAGRunStatus
			h.store.beforeList = func() {
				status = h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
				h.dropCandidateFiles()
				h.events.add(status)
			}
			require.NoError(t, h.scanner.scan(h.ctx))
			h.store.beforeList = nil

			h.expectRetry(status)
			h.advance(retryScanInterval)
			require.NoError(t, h.scanner.scan(h.ctx))
			h.queue.AssertExpectations(t)
		})
	}
}

// A retry that fails before it starts fails the same attempt again. The event
// store keeps the event of that failure too, so the next retry follows its
// backoff and does not wait for a full scan.
func TestRetryScannerRetriesSameAttemptAgain(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	eventDir := t.TempDir()
	store, err := fileeventstore.New(eventDir)
	require.NoError(t, err)
	collector, err := fileeventstore.NewCollector(eventDir, 0)
	require.NoError(t, err)
	events := eventstore.New(store)
	h.ctx = eventstore.WithContext(h.ctx, events, eventstore.Source{Service: eventstore.SourceServiceScheduler})
	h.scanner.events = events
	require.NoError(t, h.scanner.scan(h.ctx))

	status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
	require.NoError(t, collector.DrainOnce(h.ctx))
	h.expectRetry(status)
	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	h.queue.AssertExpectations(t)

	_, swapped, err := h.repository.CompareAndSwapLatestAttemptStatus(h.ctx, status.DAGRun(), status.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			latest.Status = ir.Failed
			latest.FinishedAt = h.now.Format(time.RFC3339)
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, swapped)
	require.NoError(t, collector.DrainOnce(h.ctx))

	h.expectRetry(status)
	for range int(h.dag.RetryPolicy.Interval / retryScanInterval) {
		h.advance(retryScanInterval)
		require.NoError(t, h.scanner.scan(h.ctx))
	}
	h.queue.AssertExpectations(t)
}

// A dequeue aborts and hides the retry that waited in the queue. A run in
// the list, whose retry was queued by hand and then dequeued, gets no
// automatic retry when it becomes due, also while a newer attempt holds no
// status yet.
func TestRetryScannerKeepsDequeue(t *testing.T) {
	t.Parallel()

	for name, statusless := range map[string]bool{"dequeued": false, "retried by hand after a dequeue": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetryListHarness(t)
			status := h.writeFailedRun("failed-run", h.now.Add(-30*time.Second))
			require.NoError(t, h.scanner.scan(h.ctx))
			require.Contains(t, h.scanner.awaiting, status.DAGRun())

			dequeued := h.createRetryAttempt(status, "failed-run-retry-0")
			dequeued.Status = ir.Aborted
			h.writeAttempt(dequeued, true)
			if statusless {
				h.createRetryAttempt(status, "failed-run-retry-1")
			}

			h.advance(time.Minute)
			require.NoError(t, h.scanner.scan(h.ctx))
			h.queue.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			assert.Empty(t, h.scanner.awaiting)
		})
	}
}

// A run that an event says failed stays listed while the run, or the failed
// attempt, cannot be read yet, as a network file system can show another
// host's writes late. It is retried at the scan after they can, and not from
// an older attempt before.
func TestRetryScannerWaitsForAnnouncedAttempt(t *testing.T) {
	t.Parallel()

	// Each case returns the failed attempt that the event announces, and a
	// function that makes it readable.
	cases := map[string]func(h *retryListHarness) (*ir.DAGRunStatus, func()){
		"run not visible yet": func(h *retryListHarness) (*ir.DAGRunStatus, func()) {
			announced := ir.InitialStatus(h.dag)
			announced.DAGRunID = "failed-run"
			announced.AttemptID = "failed-run-attempt"
			announced.Status = ir.Failed
			return &announced, func() { h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute)) }
		},
		"retry not visible yet": func(h *retryListHarness) (*ir.DAGRunStatus, func()) {
			status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
			queued := *status
			queued.Status = ir.Queued
			h.writeAttempt(&queued, false)
			announced := *status
			announced.AttemptID = "failed-run-retry"
			return &announced, func() {
				h.createRetryAttempt(status, announced.AttemptID)
				h.writeAttempt(&announced, false)
			}
		},
		"retry with no status yet": func(h *retryListHarness) (*ir.DAGRunStatus, func()) {
			status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
			announced := h.createRetryAttempt(status, "failed-run-retry")
			return announced, func() { h.writeAttempt(announced, false) }
		},
	}
	for name, announce := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetryListHarness(t)
			require.NoError(t, h.scanner.scan(h.ctx))
			announced, show := announce(h)
			h.events.add(announced)
			h.expectRetry(announced)

			h.advance(retryScanInterval)
			require.NoError(t, h.scanner.scan(h.ctx))
			h.queue.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			require.Contains(t, h.scanner.awaiting, announced.DAGRun())

			show()
			h.advance(retryScanInterval)
			require.NoError(t, h.scanner.scan(h.ctx))
			h.queue.AssertExpectations(t)
			assert.Empty(t, h.scanner.awaiting)
		})
	}
}

// An event that is older than the run's latest attempt leaves the list at
// the first read.
func TestRetryScannerDropsEventOlderThanLatestAttempt(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	require.NoError(t, h.scanner.scan(h.ctx))
	status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
	h.events.add(status)
	retry := h.createRetryAttempt(status, "failed-run-retry")
	retry.Status = ir.Running
	retry.FinishedAt = ""
	h.writeAttempt(retry, false)

	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	h.queue.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	assert.Empty(t, h.scanner.awaiting)
}

// The event of a run with no automatic retry left, as one of a DAG without
// a retry policy, or one that used up its retries, lists no run, so the
// scan reads none.
func TestRetryScannerSkipsEventWithNoRetryLeft(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	require.NoError(t, h.scanner.scan(h.ctx))
	noPolicy := h.writeFailedRun("no-policy-run", h.now.Add(-2*time.Minute))
	noPolicy.AutoRetryLimit = 0
	h.writeAttempt(noPolicy, false)
	exhausted := h.writeFailedRun("exhausted-run", h.now.Add(-2*time.Minute))
	exhausted.AutoRetryCount = exhausted.AutoRetryLimit
	h.writeAttempt(exhausted, false)
	h.events.add(noPolicy)
	h.events.add(exhausted)

	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	assert.Empty(t, h.scanner.awaiting)
	assert.Zero(t, h.store.reads)
}

// A run leaves the list once it is removed, and once the retry window
// passed. A run whose failed status cannot be read yet stays until the
// status can.
func TestRetryScannerForgetsRuns(t *testing.T) {
	t.Parallel()

	t.Run("removed", func(t *testing.T) {
		t.Parallel()

		h := newRetryListHarness(t)
		status := h.writeFailedRun("failed-run", h.now.Add(-30*time.Second))
		require.NoError(t, h.scanner.scan(h.ctx))
		require.Contains(t, h.scanner.awaiting, status.DAGRun())

		require.NoError(t, h.repository.RemoveDAGRun(h.ctx, status.DAGRun(), persis.DAGRunRemoveOptions{}))
		h.advance(time.Minute)
		require.NoError(t, h.scanner.scan(h.ctx))
		assert.Empty(t, h.scanner.awaiting)
	})

	t.Run("window passed", func(t *testing.T) {
		t.Parallel()

		h := newRetryListHarness(t)
		h.scanner.retryWindow = time.Hour
		// The run leaves the window in 30 seconds, and waits for its retry
		// 30 seconds more.
		status := h.writeFailedRunCreated("failed-run", h.now.Add(-59*time.Minute-30*time.Second), h.now.Add(-30*time.Second))
		require.NoError(t, h.scanner.scan(h.ctx))
		require.Contains(t, h.scanner.awaiting, status.DAGRun())

		h.advance(time.Minute)
		require.NoError(t, h.scanner.scan(h.ctx))
		h.queue.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		assert.Empty(t, h.scanner.awaiting)
	})

	t.Run("status not readable yet", func(t *testing.T) {
		t.Parallel()

		h := newRetryListHarness(t)
		require.NoError(t, h.scanner.scan(h.ctx))
		status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
		failed := *status
		// The event comes before the failed status can be read.
		status.Status = ir.Running
		status.FinishedAt = ""
		h.writeAttempt(status, false)
		h.dropCandidateFiles()
		h.events.add(&failed)

		h.advance(retryScanInterval)
		require.NoError(t, h.scanner.scan(h.ctx))
		require.Contains(t, h.scanner.awaiting, status.DAGRun())

		h.writeAttempt(&failed, false)
		h.dropCandidateFiles()
		h.expectRetry(&failed)
		h.advance(retryScanInterval)
		require.NoError(t, h.scanner.scan(h.ctx))
		h.queue.AssertExpectations(t)
		assert.Empty(t, h.scanner.awaiting)
	})
}

// Between full scans, a listed run whose retry is held is not read while the
// hold lasts, so that the scans cost the same however many runs are held.
// The scan after the hold ends retries the run.
func TestRetryScannerReadsNoHeldRun(t *testing.T) {
	t.Parallel()

	holds := map[string]func(h *retryListHarness, status *ir.DAGRunStatus, held *bool){
		"suspended DAG": func(h *retryListHarness, _ *ir.DAGRunStatus, held *bool) {
			h.scanner.isSuspended = func(context.Context, string) (bool, error) { return *held, nil }
		},
		"paused scheduler": func(h *retryListHarness, status *ir.DAGRunStatus, held *bool) {
			// A pause alone holds a backfill run.
			status.BackfillID = "backfill"
			h.writeAttempt(status, false)
			h.scanner.isPaused = func(context.Context) (bool, error) { return *held, nil }
		},
		"disabled DAG": func(h *retryListHarness, _ *ir.DAGRunStatus, held *bool) {
			h.scanner.isDisabled = func(context.Context, *ir.DAG) bool { return *held }
		},
	}
	for name, hold := range holds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetryListHarness(t)
			held := true
			status := h.writeFailedRun("failed-run", h.now.Add(-2*time.Minute))
			hold(h, status, &held)
			require.NoError(t, h.scanner.scan(h.ctx))
			require.Contains(t, h.scanner.awaiting, status.DAGRun())

			for range 3 {
				h.advance(retryScanInterval)
				require.NoError(t, h.scanner.scan(h.ctx))
			}
			assert.Zero(t, h.store.reads, "a held run is not read")
			assert.Equal(t, 1, h.store.lists)

			held = false
			h.expectRetry(status)
			h.advance(retryScanInterval)
			require.NoError(t, h.scanner.scan(h.ctx))
			h.queue.AssertExpectations(t)
			assert.Empty(t, h.scanner.awaiting)
		})
	}
}

// Above its limit, the list is dropped and every scan lists every candidate,
// so no retry is lost.
func TestRetryScannerAboveListLimit(t *testing.T) {
	t.Parallel()

	h := newRetryListHarness(t)
	h.scanner.listLimit = 1
	require.NoError(t, h.scanner.scan(h.ctx))
	first := h.writeFailedRun("first-run", h.now.Add(-2*time.Minute))
	second := h.writeFailedRun("second-run", h.now.Add(-2*time.Minute))
	h.events.add(first)
	h.events.add(second)

	h.expectRetry(first)
	h.expectRetry(second)
	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	h.queue.AssertExpectations(t)
	assert.Nil(t, h.scanner.awaiting)
	assert.Equal(t, 2, h.store.lists)

	h.advance(retryScanInterval)
	require.NoError(t, h.scanner.scan(h.ctx))
	assert.Equal(t, 3, h.store.lists, "every scan lists every candidate")
}

// Without events, or while they cannot be read, every scan lists every
// candidate, as v2.31.1 did.
func TestRetryScannerWithoutEventsListsEveryScan(t *testing.T) {
	t.Parallel()

	for name, events := range map[string]dagRunEventReader{
		"no event store":    nil,
		"unreadable events": &retryEvents{err: errors.New("unreadable")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetryListHarness(t)
			h.scanner.events = events
			for range 3 {
				require.NoError(t, h.scanner.scan(h.ctx))
				h.advance(retryScanInterval)
			}
			assert.Equal(t, 3, h.store.lists)
			assert.Nil(t, h.scanner.awaiting)
		})
	}
}

// Between full scans, a scan with no event and no due retry reads no run
// history, also while a listed run waits for its backoff.
func TestRetryScannerIdleMarkedScanReadsNoHistory(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 14, 14, 0, 0, 0, time.UTC)
	dag := &ir.DAG{Name: "retry-dag", RetryPolicy: &ir.DAGRetryPolicy{Limit: 3, Interval: time.Hour}}
	waiting := &ir.DAGRunStatus{
		Name:       dag.Name,
		DAGRunID:   "waiting-run",
		AttemptID:  "waiting-attempt",
		Status:     ir.Failed,
		FinishedAt: now.Add(-time.Minute).Format(time.RFC3339),
	}
	store := newRetryScannerStore(dag, waiting)
	clock := now
	scanner, err := NewRetryScanner(store.repository(), &testutil.MockQueueStore{}, nil, 24*time.Hour, func() time.Time { return clock })
	require.NoError(t, err)
	scanner.events = &retryEvents{}

	require.NoError(t, scanner.scan(context.Background()))
	require.Contains(t, scanner.awaiting, waiting.DAGRun())
	for range int(retryFullScanInterval/retryScanInterval) - 1 {
		clock = clock.Add(retryScanInterval)
		require.NoError(t, scanner.scan(context.Background()))
	}
	assert.Len(t, store.listCalls, 1)
	assert.Zero(t, store.findAttemptCalls)
	assert.Zero(t, store.latestAttemptCalls)

	clock = clock.Add(retryScanInterval)
	require.NoError(t, scanner.scan(context.Background()))
	assert.Len(t, store.listCalls, 2, "the full scan comes every 10 minutes")
}

// BenchmarkRetryListHeap reports the heap that a full list holds per run,
// read from events and kept after the events are dropped. The names are 24
// bytes, and the run and attempt IDs 36, as UUIDs are.
func BenchmarkRetryListHeap(b *testing.B) {
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)

		events := &retryEvents{}
		for i := range retryListLimit {
			events.add(&ir.DAGRunStatus{
				Name:           fmt.Sprintf("nightly-warehouse-%06d", i%2000),
				DAGRunID:       fmt.Sprintf("0190a8e2-7c1b-7d3e-9f40-%012d", i),
				AttemptID:      fmt.Sprintf("0190a8e2-7c1b-7d3e-9f41-%012d", i),
				Status:         ir.Failed,
				AutoRetryLimit: 3,
			})
		}
		scanner := &RetryScanner{events: events, awaiting: make(map[ir.DAGRunRef]retryEntry), cursor: retryEventCursor(0), listLimit: retryListLimit}
		require.NoError(b, scanner.readEvents(context.Background(), time.Now()))
		require.Len(b, scanner.awaiting, retryListLimit)
		scanner.events = nil

		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/retryListLimit, "B/run")
		runtime.KeepAlive(scanner.awaiting)
	}
}

// retryListHarness runs a retry scanner that follows events over a file
// store, with a clock that tests move.
type retryListHarness struct {
	t          *testing.T
	ctx        context.Context
	now        time.Time
	dag        *ir.DAG
	baseDir    string
	store      *listingStore
	repository *persis.DAGRunRepository
	events     *retryEvents
	queue      *testutil.MockQueueStore
	scanner    *RetryScanner
}

func newRetryListHarness(t *testing.T) *retryListHarness {
	h := &retryListHarness{
		t:       t,
		ctx:     context.Background(),
		now:     time.Date(2026, 3, 14, 14, 0, 0, 0, time.UTC),
		dag:     &ir.DAG{Name: "retry-dag", RetryPolicy: &ir.DAGRetryPolicy{Limit: 3, Interval: time.Minute}},
		baseDir: t.TempDir(),
		events:  &retryEvents{},
		queue:   &testutil.MockQueueStore{},
	}
	h.store = &listingStore{Store: filedagrun.NewStore(h.baseDir)}
	h.repository = persis.NewDAGRunRepository(h.store, filedagrun.NewWorkDirStore(filepath.Join(h.baseDir, ".work"), h.baseDir), persis.DAGRunRepositoryOptions{})
	scanner, err := NewRetryScanner(h.repository, h.queue, nil, 24*time.Hour, func() time.Time { return h.now })
	require.NoError(t, err)
	scanner.events = h.events
	h.scanner = scanner
	return h
}

func (h *retryListHarness) advance(d time.Duration) {
	h.now = h.now.Add(d)
}

// writeFailedRun stores a run of the harness DAG that was created a minute
// before it failed at ended.
func (h *retryListHarness) writeFailedRun(runID string, ended time.Time) *ir.DAGRunStatus {
	return h.writeFailedRunCreated(runID, ended.Add(-time.Minute), ended)
}

func (h *retryListHarness) writeFailedRunCreated(runID string, created, ended time.Time) *ir.DAGRunStatus {
	h.t.Helper()
	attempt, err := h.repository.CreateAttempt(h.ctx, h.dag, created, runID, persis.DAGRunCreateAttemptOptions{AttemptID: runID + "-attempt"})
	require.NoError(h.t, err)
	status := ir.InitialStatus(h.dag)
	status.DAGRunID = runID
	status.AttemptID = attempt.ID()
	status.Status = ir.Failed
	status.StartedAt = created.Format(time.RFC3339)
	status.FinishedAt = ended.Format(time.RFC3339)
	h.writeAttempt(&status, false)
	return &status
}

// createRetryAttempt adds a retry attempt with no status to the run of status,
// and returns the status it would write.
func (h *retryListHarness) createRetryAttempt(status *ir.DAGRunStatus, attemptID string) *ir.DAGRunStatus {
	h.t.Helper()
	_, err := h.repository.CreateAttempt(h.ctx, h.dag, h.now, status.DAGRunID, persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: attemptID})
	require.NoError(h.t, err)
	retry := *status
	retry.AttemptID = attemptID
	return &retry
}

// writeAttempt writes status to its attempt, and hides the attempt as a
// dequeue does when hide is set.
func (h *retryListHarness) writeAttempt(status *ir.DAGRunStatus, hide bool) {
	h.t.Helper()
	ref := status.DAGRun()
	attempts, err := h.repository.ListAttempts(h.ctx, ref)
	require.NoError(h.t, err)
	for _, attempt := range attempts {
		if attempt.ID() != status.AttemptID {
			continue
		}
		require.NoError(h.t, attempt.Open(h.ctx))
		require.NoError(h.t, attempt.Write(h.ctx, *status))
		require.NoError(h.t, attempt.Close(h.ctx))
		if hide {
			require.NoError(h.t, attempt.Hide(h.ctx))
		}
		return
	}
	h.t.Fatalf("attempt %s of %s not found", status.AttemptID, ref)
}

// dropCandidateFiles removes the candidate files of the full scan, so that
// only an event leads the scanner to a run.
func (h *retryListHarness) dropCandidateFiles() {
	h.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(h.baseDir, h.dag.Name, "dag-runs", "*", "*", "*", ".dagrun.retry-candidates"))
	require.NoError(h.t, err)
	for _, dir := range dirs {
		entries, err := fileutil.ReadDir(dir)
		require.NoError(h.t, err)
		for _, entry := range entries {
			require.NoError(h.t, fileutil.Remove(filepath.Join(dir, entry.Name())))
		}
	}
}

func (h *retryListHarness) expectRetry(status *ir.DAGRunStatus) {
	h.queue.On("Enqueue", mock.Anything, h.dag.ProcGroup(), queuedomain.PriorityOf(status), status.DAGRun()).
		Return(nil).
		Once()
}

// listingStore is a file store that counts its full listings of the retry
// candidates, and runs beforeList before each, and its reads of one run.
type listingStore struct {
	*filedagrun.Store

	lists      int
	beforeList func()
	reads      int
}

func (s *listingStore) ListRetryCandidates(ctx context.Context, from persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	s.lists++
	if s.beforeList != nil {
		s.beforeList()
	}
	return s.Store.ListRetryCandidates(ctx, from)
}

func (s *listingStore) LatestRetryStatus(ctx context.Context, ref ir.DAGRunRef, attemptID string, from persis.TimeInUTC) (*ir.DAGRunStatus, error) {
	s.reads++
	return s.Store.LatestRetryStatus(ctx, ref, attemptID, from)
}

// retryEvents is an event store whose cursor counts the events read.
type retryEvents struct {
	events []*eventstore.Event
	err    error
}

func (e *retryEvents) add(status *ir.DAGRunStatus) {
	e.events = append(e.events, eventstore.NewDAGRunEvent(eventstore.Source{}, eventstore.TypeDAGRunFailed, status, nil))
}

func (e *retryEvents) DAGRunHeadCursor(context.Context) (eventstore.DAGRunCursor, error) {
	if e.err != nil {
		return eventstore.DAGRunCursor{}, e.err
	}
	return retryEventCursor(len(e.events)), nil
}

func (e *retryEvents) ReadDAGRunEvents(_ context.Context, cursor eventstore.DAGRunCursor) ([]*eventstore.Event, eventstore.DAGRunCursor, error) {
	if e.err != nil {
		return nil, eventstore.DAGRunCursor{}, e.err
	}
	read, err := strconv.Atoi(cursor.LastInboxFile)
	if err != nil {
		return nil, eventstore.DAGRunCursor{}, err
	}
	return e.events[read:], retryEventCursor(len(e.events)), nil
}

func retryEventCursor(read int) eventstore.DAGRunCursor {
	return eventstore.DAGRunCursor{LastInboxFile: strconv.Itoa(read)}
}
