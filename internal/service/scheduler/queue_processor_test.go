// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/proc"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const freshDistributedTestThreshold = time.Hour

type syncBuffer struct {
	buf  *bytes.Buffer
	lock sync.Mutex
}

func (b *syncBuffer) Write(p []byte) (n int, err error) {
	b.lock.Lock()
	defer b.lock.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.lock.Lock()
	defer b.lock.Unlock()
	return b.buf.String()
}

type queueFixture struct {
	t                *testing.T
	ctx              context.Context
	logBuffer        *syncBuffer
	dagRunRepository *persis.DAGRunRepository
	leaseStore       dispatch.DAGRunLeaseStore
	dispatchStore    dispatch.DispatchTaskStore
	distributedDir   string
	queueStore       *store.QueueStore
	procRepository   queueProcessRepository
	processor        *QueueProcessor
	dag              *ir.DAG
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	t.Parallel()

	tmpDir := t.TempDir()
	distributedDir := filepath.Join(tmpDir, "distributed")
	leaseCollection := file.NewCollection(filepath.Join(distributedDir, "leases"))
	logBuffer := &syncBuffer{buf: new(bytes.Buffer)}
	ctx := logger.WithFixedLogger(context.Background(), logger.NewLogger(
		logger.WithDebug(), logger.WithFormat("text"), logger.WithWriter(logBuffer),
	))

	return &queueFixture{
		t: t, ctx: ctx, logBuffer: logBuffer,
		distributedDir: distributedDir,
		dagRunRepository: testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{
			LatestStatusToday: true,
			ResumeWatches:     store.NewResumeWatchStore(file.NewCollection(filepath.Join(tmpDir, "resume-watches"))),
		}),
		leaseStore:     store.NewDAGRunLeaseStore(leaseCollection),
		dispatchStore:  store.NewDispatchTaskStore(file.NewCollection(distributedDir)),
		queueStore:     store.NewQueueStore(file.NewCollection(filepath.Join(tmpDir, "queue"))),
		procRepository: newSchedulerTestProcRepository(filepath.Join(tmpDir, "proc"), nil),
	}
}

func newSchedulerTestProcRepository(procDir string, cfg *config.Config) *persis.ProcRepository {
	opts := []proc.StoreOption{}
	if cfg != nil {
		opts = append(opts,
			proc.WithHeartbeatInterval(cfg.Proc.HeartbeatInterval),
			proc.WithStaleThreshold(cfg.Proc.StaleThreshold),
		)
	}
	return persis.NewProcRepository(proc.New(procDir, opts...))
}

func TestWithDispatchTaskStoreClearsAdmissionStore(t *testing.T) {
	t.Parallel()

	distributedDir := filepath.Join(t.TempDir(), "distributed")
	admissionStore := store.NewDispatchTaskStore(file.NewCollection(distributedDir))
	processor := &QueueProcessor{dispatchAdmissionStore: admissionStore}

	WithDispatchTaskStore(&mockDispatchTaskStore{})(processor)

	assert.Nil(t, processor.dispatchAdmissionStore)
}

func (f *queueFixture) withDAG(name string, maxActiveRuns int) *queueFixture {
	f.dag = &ir.DAG{
		Name: name, MaxActiveRuns: maxActiveRuns,
		YamlData: fmt.Appendf(nil, "name: %s\nmax_active_runs: %d\nsteps:\n  - name: test\n    command: echo hello", name, maxActiveRuns),
		Steps:    []ir.Step{{Name: "test", Command: "echo hello"}},
	}
	return f
}

func (f *queueFixture) enqueueRuns(n int) *queueFixture {
	for i := 1; i <= n; i++ {
		runID := fmt.Sprintf("run-%d", i)
		run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(f.t, err)
		require.NoError(f.t, run.Open(f.ctx))
		st := ir.InitialStatus(f.dag)
		st.Status, st.DAGRunID = ir.Queued, runID
		require.NoError(f.t, run.Write(f.ctx, st))
		require.NoError(f.t, run.Close(f.ctx))
		require.NoError(f.t, f.queueStore.Enqueue(f.ctx, f.dag.Name, queuedomain.QueuePriorityHigh, ir.NewDAGRunRef(f.dag.Name, runID)))
	}
	return f
}

func (f *queueFixture) withProcessor(cfg config.Queues, opts ...QueueProcessorOption) *queueFixture {
	options := append([]QueueProcessorOption{
		WithBackoffConfig(BackoffConfig{InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, MaxRetries: 2}),
		WithDAGRunLeaseStore(f.leaseStore),
	}, opts...)
	f.processor = NewQueueProcessor(f.queueStore, f.dagRunRepository, f.procRepository,
		localDAGExecutor(unlaunchableExecutable(f.t)),
		cfg, options...,
	)
	f.dispatchStore = store.NewDispatchTaskStore(
		file.NewCollection(f.distributedDir),
		store.WithDispatchReservationTTL(f.processor.leaseStaleThresholdOrDefault()),
	)
	f.processor.dispatchTaskStore = f.dispatchStore
	return f
}

// withExecutable makes the processor launch local runs with executable.
func (f *queueFixture) withExecutable(executable string) *queueFixture {
	f.processor.dagExecutor = localDAGExecutor(executable)
	return f
}

func localDAGExecutor(executable string) *DAGExecutor {
	return NewDAGExecutor(
		nil,
		launcher.NewSubCmdBuilder(&config.Config{Paths: config.PathsConfig{Executable: executable}}),
		config.ExecutionModeLocal,
		"",
	)
}

// unlaunchableExecutable returns a path that exists but cannot be executed,
// so a launch fails for a reason other than a missing executable.
func unlaunchableExecutable(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// reachRetryScan moves the queue's parked scan to its retry time, as the
// fallback interval passing would.
func reachRetryScan(t *testing.T, q *queue) {
	t.Helper()
	q.mu.Lock()
	generation := q.scanGeneration
	retryAt := q.scanRetryAt
	q.mu.Unlock()
	require.False(t, retryAt.IsZero())
	_, parked := q.scanPosition(generation, retryAt)
	require.False(t, parked)
}

func (f *queueFixture) simulateQueue(maxConcurrency int, isGlobal bool) *queueFixture {
	f.processor.queues.Store(f.dag.Name, &queue{maxConcurrency: maxConcurrency, isGlobal: isGlobal})
	return f
}

func (f *queueFixture) logs() string { return f.logBuffer.String() }

func (f *queueFixture) getQueue(name string) *queue {
	v, ok := f.processor.queues.Load(name)
	require.True(f.t, ok, "Queue %s should exist", name)
	return v.(*queue)
}

func (f *queueFixture) enqueueWithPriority(runID string, priority queuedomain.QueuePriority) {
	f.enqueueToQueue(f.dag.Name, runID, priority)
}

func (f *queueFixture) enqueueRunWithTrigger(runID string, triggerType ir.TriggerType, edits ...func(*ir.DAGRunStatus)) {
	f.enqueueToQueueWithTrigger(f.dag.Name, runID, queuedomain.QueuePriorityHigh, triggerType, edits...)
}

func (f *queueFixture) enqueueToQueue(queueName, runID string, priority queuedomain.QueuePriority) {
	f.enqueueToQueueWithTrigger(queueName, runID, priority, ir.TriggerTypeUnknown)
}

func (f *queueFixture) enqueueToQueueWithTrigger(queueName, runID string, priority queuedomain.QueuePriority, triggerType ir.TriggerType, edits ...func(*ir.DAGRunStatus)) {
	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	require.NoError(f.t, run.Open(f.ctx))
	st := ir.InitialStatus(f.dag)
	st.Status, st.DAGRunID = ir.Queued, runID
	st.AttemptID = run.ID()
	st.TriggerType = triggerType
	for _, edit := range edits {
		edit(&st)
	}
	require.NoError(f.t, run.Write(f.ctx, st))
	require.NoError(f.t, run.Close(f.ctx))
	require.NoError(f.t, f.queueStore.Enqueue(f.ctx, queueName, priority, ir.NewDAGRunRef(f.dag.Name, runID)))
}

func TestQueueProcessor_LocalQueueAlwaysFIFO(t *testing.T) {
	// Local queue should always use maxConcurrency=1, ignoring DAG's maxActiveRuns=5
	f := newQueueFixture(t).withDAG("local-dag", 5).enqueueRuns(3).
		withProcessor(config.Queues{}).simulateQueue(1, false)

	// Verify initial maxConcurrency is 1
	require.Equal(t, 1, f.getQueue("local-dag").getMaxConcurrency())

	f.processor.ProcessQueueItems(f.ctx, "local-dag")

	// Verify maxConcurrency is STILL 1 (not updated to DAG's 5)
	assert.Equal(t, 1, f.getQueue("local-dag").getMaxConcurrency(), "Local queue should always have maxConcurrency=1")
}

func TestQueueProcessor_GlobalQueue(t *testing.T) {
	f := newQueueFixture(t).withDAG("global-dag", 1).withProcessor(config.Queues{
		Enabled: true, Config: []config.QueueConfig{{Name: "global-queue", MaxActiveRuns: 3}},
	})

	for i := 1; i <= 3; i++ {
		f.enqueueToQueue("global-queue", fmt.Sprintf("run-%d", i), queuedomain.QueuePriorityHigh)
	}

	require.Equal(t, 3, f.getQueue("global-queue").getMaxConcurrency())

	f.processor.ProcessQueueItems(f.ctx, "global-queue")
	assert.Contains(t, f.logs(), "count=3")
}

func TestQueueProcessor_PermanentStartupFailureIsFailedAndDequeued(t *testing.T) {
	f := newQueueFixture(t).withDAG("fifo-dag", 1)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeManual)
	f.enqueueRunWithTrigger("run-2", ir.TriggerTypeManual)
	f.withProcessor(config.Queues{
		Enabled: true,
		Config:  []config.QueueConfig{{Name: "fifo-dag", MaxActiveRuns: 1}},
	}).simulateQueue(1, false).withExecutable(unlaunchableExecutable(t))

	f.processor.ProcessQueueItems(f.ctx, "fifo-dag")

	items, err := f.queueStore.List(f.ctx, "fifo-dag")
	require.NoError(t, err)
	require.Len(t, items, 1)

	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef("fifo-dag", "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Failed, status.Status)
	assert.NotEmpty(t, status.Error)
	assert.NotEmpty(t, status.FinishedAt)
}

func TestQueueProcessor_PriorityOrdering(t *testing.T) {
	f := newQueueFixture(t).withDAG("priority-dag", 1).withProcessor(config.Queues{})

	// Enqueue low priority first, then high priority
	f.enqueueWithPriority("low-1", queuedomain.QueuePriorityLow)
	f.enqueueWithPriority("low-2", queuedomain.QueuePriorityLow)
	f.enqueueWithPriority("high-1", queuedomain.QueuePriorityHigh)
	f.enqueueWithPriority("high-2", queuedomain.QueuePriorityHigh)

	// Queue reads should return high priority first, then low priority.
	expectedOrder := []string{"high-1", "high-2", "low-1", "low-2"}
	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	require.Len(t, items, len(expectedOrder))
	for i, expectedID := range expectedOrder {
		ref, err := items[i].Data()
		require.NoError(t, err)
		assert.Equal(t, expectedID, ref.ID)
	}
}

func TestQueueProcessor_ConcurrencyLimit(t *testing.T) {
	f := newQueueFixture(t).withDAG("conc-dag", 1).enqueueRuns(3).
		withProcessor(config.Queues{}).simulateQueue(1, false)

	// Process with maxConcurrency=1
	f.processor.ProcessQueueItems(f.ctx, "conc-dag")

	// Should only process 1 item at a time, leaving 2 in queue
	items, err := f.queueStore.List(f.ctx, "conc-dag")
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(items), 2, "Concurrency limit should prevent processing all at once")
}

func TestQueueProcessor_PreservesSameRunItemEnqueuedDuringDispatch(t *testing.T) {
	f := newQueueFixture(t).withDAG("same-run-redispatch", 1).enqueueRuns(1).
		withProcessor(config.Queues{}).simulateQueue(1, false)

	initialItems, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	require.Len(t, initialItems, 1)
	initialItemID := initialItems[0].ID()
	runRef := ir.NewDAGRunRef(f.dag.Name, "run-1")

	procRepository := &mockProcRepository{}
	procRepository.On("CountAlive", mock.Anything, f.dag.Name).Return(0, nil).Once()
	procRepository.On("IsRunAlive", mock.Anything, f.dag.Name, runRef).Return(false, nil).Once()
	var enqueueErr error
	procRepository.On("IsRunAlive", mock.Anything, f.dag.Name, runRef).
		Run(func(mock.Arguments) {
			enqueueErr = f.queueStore.Enqueue(f.ctx, f.dag.Name, queuedomain.QueuePriorityLow, runRef)
		}).
		Return(true, nil).
		Once()

	f.processor.procRepository = procRepository
	f.processor.dagExecutor = NewDAGExecutor(&mockDispatcher{}, nil, config.ExecutionModeDistributed, "")

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	require.NoError(t, enqueueErr)
	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.NotEqual(t, initialItemID, items[0].ID())
	remainingRef, err := items[0].Data()
	require.NoError(t, err)
	assert.Equal(t, runRef, *remainingRef)
	procRepository.AssertExpectations(t)
}

func TestQueueProcessor_CountsFreshDistributedRunsAgainstQueueConcurrency(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-conc-dag", 1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold)).
		simulateQueue(1, false)

	runningAttempt, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), "running-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, runningAttempt.Open(f.ctx))
	runningStatus := ir.InitialStatus(f.dag)
	runningStatus.Status = ir.Queued
	runningStatus.DAGRunID = "running-run"
	runningStatus.AttemptID = runningAttempt.ID()
	runningStatus.WorkerID = "worker-1"
	require.NoError(t, runningAttempt.Write(f.ctx, runningStatus))
	require.NoError(t, runningAttempt.Close(f.ctx))
	require.NoError(t, f.leaseStore.Upsert(f.ctx, dispatch.DAGRunLease{
		AttemptKey:      ir.GenerateAttemptKey(f.dag.Name, "running-run", f.dag.Name, "running-run", runningAttempt.ID()),
		DAGRun:          ir.NewDAGRunRef(f.dag.Name, "running-run"),
		Root:            ir.NewDAGRunRef(f.dag.Name, "running-run"),
		AttemptID:       runningAttempt.ID(),
		QueueName:       f.dag.Name,
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	f.enqueueRuns(1)

	f.processor.ProcessQueueItems(f.ctx, "distributed-conc-dag")

	items, err := f.queueStore.List(f.ctx, "distributed-conc-dag")
	require.NoError(t, err)
	require.Len(t, items, 1, "fresh distributed lease should consume the only queue slot")
	assert.Contains(t, f.logs(), "Max concurrency reached")
}

func TestQueueProcessor_RechecksDistributedCapacityAfterLeaseRelease(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-recheck-dag", 1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold)).
		simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")

	const activeAttemptKey = "active-attempt"
	require.NoError(t, f.leaseStore.Upsert(f.ctx, dispatch.DAGRunLease{
		AttemptKey:      activeAttemptKey,
		QueueName:       f.dag.Name,
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	f.enqueueRuns(1)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)
	require.Zero(t, dispatcher.callCount.Load())
	assert.Empty(t, f.processor.wakeUpCh, "a full queue should wait for a capacity change")

	require.NoError(t, f.leaseStore.Delete(f.ctx, activeAttemptKey))
	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)
	assert.Equal(t, int32(1), dispatcher.callCount.Load())
}

func TestSchedulerWakesOnLeaseRelease(t *testing.T) {
	t.Run("Leased", func(t *testing.T) { testLeaseRelease(t, false) })
	t.Run("CachedPending", func(t *testing.T) { testLeaseRelease(t, true) })
}

func testLeaseRelease(t *testing.T, pending bool) {
	t.Helper()
	f := newQueueFixture(t).withDAG("distributed-wake", 1).enqueueRuns(1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold)).
		simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")

	// The coordinator uses a separate store over the same lease files.
	fixture := newHASchedulerFixture(t)
	fixture.cfg.Paths.DataDir = filepath.Dir(f.distributedDir)
	fixture.queueStore = f.queueStore
	coordinator := file.NewServerStores(fixture.cfg)
	lease := dispatch.DAGRunLease{
		AttemptKey: "active", QueueName: f.dag.Name, WorkerID: "worker-1",
	}
	if pending {
		require.NoError(t, coordinator.DispatchTaskStore.Enqueue(f.ctx, &dispatch.DispatchTask{
			AttemptKey: lease.AttemptKey, AttemptID: "a", QueueName: lease.QueueName,
			DAGRunID: "running", Target: f.dag.Name, Operation: dispatch.DispatchOperationStart,
		}))
	} else {
		require.NoError(t, coordinator.DAGRunLeaseStore.Upsert(f.ctx, lease))
	}
	sc := newHASchedulerForTest(t, fixture, TestHooks{})
	sc.queueProcessor = f.processor
	sc.leaseReleases = file.NewServerStores(fixture.cfg).LeaseReleases
	done := startSchedulerForTest(t, sc, f.ctx)
	defer func() {
		sc.Stop(f.ctx)
		waitSchedulerStopForTest(t, done, "scheduler")
	}()

	// The first pass counts either a pending task or its lease against the only slot.
	q := f.getQueue(f.dag.Name)
	require.Eventually(t, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		capacity := q.scanGeneration.capacity
		return q.parked && capacity.distributedAliveCount+capacity.outstandingDispatchCount == 1
	}, 5*time.Second, 10*time.Millisecond)
	require.Zero(t, dispatcher.callCount.Load())
	if pending {
		// The coordinator can claim and finish the task between scheduler passes.
		claim, err := coordinator.DispatchTaskStore.ClaimNext(f.ctx, dispatch.DispatchTaskClaim{
			WorkerID: lease.WorkerID, PollerID: "poller-1",
		})
		require.NoError(t, err)
		require.NotNil(t, claim)
		require.NoError(t, coordinator.DAGRunLeaseStore.Upsert(f.ctx, lease))
		require.NoError(t, coordinator.DispatchTaskStore.DeleteClaim(f.ctx, claim.ClaimToken))
	}
	require.NoError(t, coordinator.DAGRunLeaseStore.Delete(f.ctx, lease.AttemptKey))
	require.Eventually(t, func() bool {
		return dispatcher.callCount.Load() == 1
	}, leaseReleaseMinInterval+time.Second, 10*time.Millisecond, "the next run waited for the periodic pass")
}

func TestLeaseReleaseWakesBusyNamespaces(t *testing.T) {
	t.Parallel()
	processor := func(busy bool) *QueueProcessor {
		p := &QueueProcessor{leaseReleaseCh: make(chan struct{}, 1)}
		p.hasQueuedWork.Store(busy)
		return p
	}
	busy, idle := processor(true), processor(false)
	s := &Scheduler{
		queueProcessor: processor(true),
		serverQueues:   &serverQueues{processor: processor(true)},
		units:          &namespaceUnits{},
	}
	s.units.view.Store(&map[string]*unit{
		"busy": {scheduler: &Scheduler{queueProcessor: busy}},
		"idle": {scheduler: &Scheduler{queueProcessor: idle}},
	})
	s.leaseReleased()
	s.leaseReleased()
	assert.Len(t, s.queueProcessor.leaseReleaseCh, 1)
	assert.Len(t, s.serverQueues.processor.leaseReleaseCh, 1)
	assert.Len(t, busy.leaseReleaseCh, 1)
	assert.Empty(t, idle.leaseReleaseCh)
}

// A dispatch failure that changes no queue state parks the queue until the
// fallback interval, also when a refusal only mentions a lost admission.
func TestQueueProcessor_DefersUnchangedDistributedDispatchFailure(t *testing.T) {
	for name, dispatchErr := range map[string]error{
		"unavailable": errors.New("dispatch unavailable"),
		"other refusal": backoff.PermanentError(status.Error(codes.FailedPrecondition,
			"missing dependency "+dispatch.ErrDispatchAdmissionNotFound.Error()+".txt")),
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t).withDAG("distributed-dispatch-error-dag", 1).
				withProcessor(config.Queues{}).
				simulateQueue(1, false)
			dispatcher := &mockDispatcher{errFunc: func(int32) error { return dispatchErr }}
			f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")
			f.enqueueRuns(1)

			f.processor.ProcessQueueItems(f.ctx, f.dag.Name)
			assert.Empty(t, f.processor.wakeUpCh, "a deferred dispatch should wait for a change or the fallback")
			f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

			assert.Equal(t, int32(1), dispatcher.callCount.Load())
			items, err := f.queueStore.List(f.ctx, f.dag.Name)
			require.NoError(t, err)
			require.Len(t, items, 1)
		})
	}
}

// A coordinator that finds a queue admission expired deletes it and refuses
// the handoff. Nothing about the queue's state changes after that, so the next
// pass must dispatch the run again under a new admission.
func TestQueueProcessor_RedispatchesAfterAdmissionExpires(t *testing.T) {
	f := newQueueFixture(t).withDAG("expired-admission-dag", 1)
	activeStore := store.NewActiveDistributedRunStore(file.NewCollection(filepath.Join(f.distributedDir, "active-runs")))
	admissionStore := store.NewDispatchTaskStore(
		file.NewCollection(f.distributedDir),
		store.WithDispatchAdmissionLiveness(f.leaseStore, activeStore),
	)
	f.withProcessor(config.Queues{}, WithDispatchAdmissionStore(admissionStore)).simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	dispatcher.errFunc = func(call int32) error {
		if call > 1 {
			return nil
		}
		token := dispatcher.LastRequest().AdmissionReservationToken
		assert.NoError(t, admissionStore.ReleaseAdmissionToken(f.ctx, token))
		return backoff.PermanentError(fmt.Errorf("failed to dispatch task to coordinator test-coordinator: %w",
			status.Error(codes.FailedPrecondition, "failed to enqueue task: "+dispatch.ErrDispatchAdmissionNotFound.Error())))
	}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")
	f.enqueueRuns(1)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)
	require.NotEmpty(t, f.processor.wakeUpCh, "a lost admission must schedule another pass")
	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	assert.Equal(t, int32(2), dispatcher.callCount.Load())
	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestQueueProcessor_DistributedDispatchFailsRunOnDefinitionError(t *testing.T) {
	// A dispatch rejected because the definition cannot be built can never
	// succeed, so the run is failed with the build error instead of staying
	// queued behind a generic dispatch condition.
	f := newQueueFixture(t).withDAG("broken-definition", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)
	buildErr := errors.New("field 'actions.broken_action.input_schema': failed to parse schema JSON")
	dispatcher := &mockDispatcher{errFunc: func(int32) error {
		return &dispatch.DefinitionError{Err: buildErr}
	}}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")
	f.enqueueToQueue(f.dag.Name, "run-1", queuedomain.QueuePriorityHigh)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(f.dag.Name, "run-1"))
	require.NoError(t, err)
	runStatus, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Contains(t, runStatus.Error, buildErr.Error())

	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	assert.Empty(t, items)
}

// While the service admits no run, a pass hands out no queued run and leaves
// it queued.
func TestQueueProcessor_ProcessQueueItems_HoldsRunsWhileAdmissionClosed(t *testing.T) {
	f := newQueueFixture(t).withDAG("admission-closed-dag", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)
	dispatcher := &mockDispatcher{}
	f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")
	f.enqueueRuns(1)
	gate := new(intake.Gate)
	gate.Close("Dagu is stopping and admits no new runs")
	f.processor.admission = gate

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	assert.Zero(t, dispatcher.callCount.Load())
	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

func TestQueueProcessor_ProcessQueueItems_FailsClosedOnLeaseCountError(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-count-error-dag", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)

	f.enqueueRuns(1)
	f.processor.dagRunLeaseStore = &mockLeaseStore{
		listByQueueFunc: func(context.Context, string) ([]dispatch.DAGRunLease, error) {
			return nil, errors.New("lease store unavailable")
		},
	}

	f.processor.ProcessQueueItems(f.ctx, "distributed-count-error-dag")

	items, err := f.queueStore.List(f.ctx, "distributed-count-error-dag")
	require.NoError(t, err)
	require.Len(t, items, 1, "queue should remain untouched when distributed lease counting fails")
	assert.Contains(t, f.logs(), "Failed to count distributed leases")
}

func TestQueueProcessor_StaleCorruptLeaseDoesNotBlockCapacityCheck(t *testing.T) {
	f := newQueueFixture(t).withDAG("stale-corrupt-lease-dag", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)

	leaseDir := filepath.Join(f.distributedDir, "leases")
	require.NoError(t, os.MkdirAll(leaseDir, 0o750))
	path := filepath.Join(leaseDir, "stale-corrupt.json")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	old := time.Now().Add(-2 * dagrun.DefaultStaleLeaseThreshold)
	require.NoError(t, os.Chtimes(path, old, old))

	count, err := f.processor.newQueueDispatcher().countActiveDistributedRuns(f.ctx, f.dag.Name)
	require.NoError(t, err)
	assert.Zero(t, count)
	assert.Contains(t, f.logs(), "Removed stale corrupt distributed lease entry")
}

func TestQueueProcessor_ProcessQueueItems_FailsClosedOnOutstandingDispatchCountError(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-dispatch-count-error-dag", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false)

	f.enqueueRuns(1)
	f.processor.dispatchTaskStore = &mockDispatchTaskStore{
		countOutstandingByQueueFunc: func(context.Context, string, time.Duration) (int, error) {
			return 0, errors.New("dispatch store unavailable")
		},
	}

	f.processor.ProcessQueueItems(f.ctx, "distributed-dispatch-count-error-dag")

	items, err := f.queueStore.List(f.ctx, "distributed-dispatch-count-error-dag")
	require.NoError(t, err)
	require.Len(t, items, 1, "queue should remain untouched when outstanding dispatch counting fails")
	assert.Contains(t, f.logs(), "Failed to count outstanding distributed dispatch reservations")
}

func TestQueueProcessor_CountsOutstandingDispatchReservationsAgainstQueueConcurrency(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-dispatch-reservation-dag", 1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold)).
		simulateQueue(1, false)

	f.enqueueRuns(1)

	runRef := ir.NewDAGRunRef(f.dag.Name, "run-1")
	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, runRef)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)

	require.NoError(t, f.dispatchStore.Enqueue(f.ctx, &dispatch.DispatchTask{
		DAGRunID:   runRef.ID,
		Target:     f.dag.Name,
		QueueName:  f.dag.Name,
		AttemptID:  attempt.ID(),
		AttemptKey: queueAttemptKey(runRef, attempt, status),
	}))

	f.processor.ProcessQueueItems(f.ctx, "distributed-dispatch-reservation-dag")

	items, err := f.queueStore.List(f.ctx, "distributed-dispatch-reservation-dag")
	require.NoError(t, err)
	require.Len(t, items, 1, "outstanding distributed dispatch reservations should consume queue capacity")
	assert.Contains(t, f.logs(), "Max concurrency reached")
}

// Under durable admission, a dispatched run whose task waits for a busy
// worker holds its queue slot: a local run of the same queue, limited to one
// run, must not start beside it.
func TestQueueProcessor_AdmittedDispatchHoldsSlotFromLocalRun(t *testing.T) {
	f := newQueueFixture(t).withDAG("admitted-dispatch-dag", 1)
	activeStore := store.NewActiveDistributedRunStore(file.NewCollection(filepath.Join(f.distributedDir, "active-runs")))
	admissionStore := store.NewDispatchTaskStore(
		file.NewCollection(f.distributedDir),
		store.WithDispatchAdmissionLiveness(f.leaseStore, activeStore),
	)
	f.withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold),
		WithDispatchAdmissionStore(admissionStore)).simulateQueue(1, false)

	reservation, err := admissionStore.ReserveAdmission(f.ctx, dispatch.DispatchAdmissionRequest{
		QueueName:      f.dag.Name,
		MaxConcurrency: 1,
		AttemptKey:     "remote-attempt-key",
		AttemptID:      "remote-attempt",
		DAGRun:         ir.NewDAGRunRef(f.dag.Name, "run-remote"),
		StaleThreshold: time.Minute,
	})
	require.NoError(t, err)
	require.True(t, reservation.Reserved)
	require.NoError(t, admissionStore.BindAdmission(f.ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: reservation.ReservationToken,
		Task: &dispatch.DispatchTask{
			Operation: dispatch.DispatchOperationStart, DAGRunID: "run-remote", Target: f.dag.Name,
			QueueName: f.dag.Name, AttemptID: "remote-attempt", AttemptKey: "remote-attempt-key",
		},
	}))
	f.enqueueRuns(1)

	f.processor.ProcessQueueItems(f.ctx, f.dag.Name)

	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	require.Len(t, items, 1, "the local run started beside the admitted dispatch")
	assert.Contains(t, f.logs(), "Max concurrency reached")
}

func TestQueueProcessor_SelectRunnableQueueItemsSkipsOutstandingReservations(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-select-dag", 2).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold)).
		simulateQueue(2, false)

	f.enqueueRuns(2)

	reservedRef := ir.NewDAGRunRef(f.dag.Name, "run-1")
	reservedAttempt, err := f.dagRunRepository.FindAttempt(f.ctx, reservedRef)
	require.NoError(t, err)
	reservedStatus, err := reservedAttempt.ReadStatus(f.ctx)
	require.NoError(t, err)

	require.NoError(t, f.dispatchStore.Enqueue(f.ctx, &dispatch.DispatchTask{
		DAGRunID:   reservedRef.ID,
		Target:     f.dag.Name,
		QueueName:  f.dag.Name,
		AttemptID:  reservedAttempt.ID(),
		AttemptKey: queueAttemptKey(reservedRef, reservedAttempt, reservedStatus),
	}))

	items, err := f.queueStore.List(f.ctx, "distributed-select-dag")
	require.NoError(t, err)

	runnable, err := f.processor.newQueueDispatcher().selectRunnableQueueItems(f.ctx, items, 1)
	require.NoError(t, err)
	require.Len(t, runnable, 1)

	selectedRef, err := runnable[0].Data()
	require.NoError(t, err)
	assert.Equal(t, "run-2", selectedRef.ID)
}

func TestQueueDispatcher_DistributedDispatchHandsOffWithAdmissionToken(t *testing.T) {
	f := newQueueFixture(t).withDAG("distributed-admission-dag", 1)
	f.enqueueRuns(1)

	activeStore := store.NewActiveDistributedRunStore(file.NewCollection(filepath.Join(f.distributedDir, "active-runs")))
	dispatchStore := store.NewDispatchTaskStore(
		file.NewCollection(f.distributedDir),
		store.WithDispatchAdmissionLiveness(f.leaseStore, activeStore),
	)

	items, err := f.queueStore.List(f.ctx, f.dag.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)

	runRef := ir.NewDAGRunRef(f.dag.Name, "run-1")
	procRepository := &mockProcRepository{}
	procRepository.On("IsRunAlive", mock.Anything, f.dag.Name, runRef).Return(false, nil).Once()
	dispatcher := &mockDispatcher{}

	queueDispatcher := newQueueDispatcher(queueDispatchDeps{
		queueStore:             f.queueStore,
		dagRunRepository:       f.dagRunRepository,
		procRepository:         procRepository,
		dagRunLeaseStore:       f.leaseStore,
		dispatchTaskStore:      dispatchStore,
		dispatchAdmissionStore: dispatchStore,
		dagExecutor:            NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, ""),
		backoffConfig:          BackoffConfig{InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, MaxRetries: 2, StartupGracePeriod: time.Second},
		leaseStaleThreshold:    time.Minute,
	})

	dispatched := queueDispatcher.dispatchQueuedItem(f.ctx, items[0], f.dag.Name, queueDispatchBatch{
		maxConcurrency:        1,
		nonAdmissionOccupancy: 0,
	}, &queue{}, nil)
	require.True(t, dispatched)
	assert.NotEmpty(t, dispatcher.LastRequest().AdmissionReservationToken)
	procRepository.AssertExpectations(t)
}

func TestQueueProcessorLimitsConcurrentDispatchHandoffs(t *testing.T) {
	t.Parallel()

	processor := NewQueueProcessor(nil, nil, nil, nil, config.Queues{})
	releases := make([]func(), 0, maxConcurrentDispatchHandoffs)
	for range maxConcurrentDispatchHandoffs {
		release, acquired := processor.acquireDispatchHandoff(context.Background())
		require.True(t, acquired)
		releases = append(releases, release)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, acquired := processor.acquireDispatchHandoff(canceled)
	require.False(t, acquired)

	releases[0]()
	release, acquired := processor.acquireDispatchHandoff(context.Background())
	require.True(t, acquired)
	release()
	for _, release := range releases[1:] {
		release()
	}
}

func TestQueueProcessorLimitsConcurrentQueueScans(t *testing.T) {
	t.Parallel()

	const queueCount = 16
	queueNames := make([]string, 0, queueCount)
	for i := range queueCount {
		queueNames = append(queueNames, fmt.Sprintf("queue-%02d", i))
	}
	queueStore := &blockingQueueScanStore{
		queueNames: queueNames,
		entered:    make(chan string, queueCount),
		release:    make(chan struct{}, queueCount),
	}
	processor := NewQueueProcessor(queueStore, nil, nil, nil, config.Queues{})
	ctx, cancel := context.WithCancel(context.Background())
	processor.Start(ctx, nil)
	t.Cleanup(func() {
		for range queueCount {
			queueStore.release <- struct{}{}
		}
		cancel()
		processor.Stop()
	})

	for range maxConcurrentQueueScans {
		select {
		case <-queueStore.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for queue scans to start")
		}
	}

	select {
	case queueName := <-queueStore.entered:
		t.Fatalf("queue scan limit exceeded by %s", queueName)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestQueueProcessorRestartsBoundedScanAfterCursorInvalidation(t *testing.T) {
	t.Parallel()

	queueStore := &invalidatingCursorQueueStore{}
	processor := NewQueueProcessor(queueStore, nil, nil, nil, config.Queues{})
	page, err := processor.listQueueScanPage(t.Context(), "main", "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "new-head", page.Items[0].ID())
}

func TestQueueProcessorParksCompletedBlockedScanUntilGenerationChanges(t *testing.T) {
	t.Parallel()

	queueStore := &pagedQueueScanStore{itemCount: queueScanItemLimit + 1}
	queueStore.revision.Store(1)
	procRepository := &queueScanProcRepository{alive: 1}
	processor := NewQueueProcessor(queueStore, nil, procRepository, nil, config.Queues{
		Config: []config.QueueConfig{{Name: "main", MaxActiveRuns: 1}},
	})

	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(2), queueStore.scanCalls.Load())
	select {
	case <-processor.wakeUpCh:
	default:
		t.Fatal("incomplete scan did not schedule its next page")
	}

	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(4), queueStore.scanCalls.Load())
	assert.Empty(t, processor.wakeUpCh, "the last page should park the scan")

	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(4), queueStore.scanCalls.Load(), "unchanged parked queue should not be scanned again")
	assert.Empty(t, processor.wakeUpCh)

	procRepository.setAlive(2)
	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(6), queueStore.scanCalls.Load(), "capacity changes should restart the scan")
}

func TestQueueProcessorParksQueueStateErrorsUntilGenerationChanges(t *testing.T) {
	t.Parallel()

	queueStore := &pagedQueueScanStore{itemCount: 1}
	queueStore.revision.Store(1)
	procRepository := &queueScanProcRepository{err: errors.New("process store unavailable")}
	processor := NewQueueProcessor(queueStore, nil, procRepository, nil, config.Queues{
		Config: []config.QueueConfig{{Name: "main", MaxActiveRuns: 1}},
	})

	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(1), queueStore.scanCalls.Load())
	assert.Empty(t, processor.wakeUpCh, "a queue state error should park the scan")

	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(1), queueStore.scanCalls.Load(), "unchanged queue state error should stay parked")
	assert.Empty(t, processor.wakeUpCh)

	procRepository.setState(1, nil)
	processor.ProcessQueueItems(t.Context(), "main")
	assert.Equal(t, int32(2), queueStore.scanCalls.Load(), "queue state recovery should restart the scan")
}

// A full queue passes on an enqueue, on the fallback, or once a run whose
// end no event reports frees its slot, and lists no queue in between.
func TestQueueProcessorWaitsWhileParked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		items := &pagedQueueScanStore{itemCount: 1}
		queues := &countingQueueListStore{QueueStore: items, names: []string{"main"}}
		procs := &queueScanProcRepository{alive: 1}
		processor := NewQueueProcessor(queues, nil, procs, nil, config.Queues{})
		notify := make(chan struct{})
		processor.Start(t.Context(), notify)
		defer processor.Stop()
		synctest.Wait()
		require.Equal(t, int32(1), items.scanCalls.Load())

		time.Sleep(queueProcessFallbackInterval - time.Second)
		synctest.Wait()
		require.Equal(t, int32(1), queues.lists.Load(), "a full queue should not list queues between events")

		// The watcher missed a change. The fallback must still find it.
		items.revision.Add(1)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, int32(2), items.scanCalls.Load())

		items.revision.Add(1)
		notify <- struct{}{}
		time.Sleep(queueProcessMinInterval)
		synctest.Wait()
		require.Equal(t, int32(3), items.scanCalls.Load(), "an enqueue wakes the parked queue")

		// The run holding the slot was started by another process.
		procs.setAlive(0)
		time.Sleep(queueProcessMinInterval)
		synctest.Wait()
		require.Equal(t, int32(4), items.scanCalls.Load(), "a freed slot wakes the parked queue")
	})
}

// A scan left for a retry passes at its deadline, though a wake that
// changed nothing passed the queue before it.
func TestQueueProcessorRetriesParkedScanOnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		items := &pagedQueueScanStore{itemCount: 1, itemErr: errors.New("unreadable item")}
		queues := &countingQueueListStore{QueueStore: items, names: []string{"main"}}
		processor := NewQueueProcessor(queues, nil, &queueScanProcRepository{}, nil, config.Queues{})
		notify := make(chan struct{})
		processor.Start(t.Context(), notify)
		defer processor.Stop()
		synctest.Wait()
		require.Equal(t, int32(1), items.scanCalls.Load())

		time.Sleep(queueProcessFallbackInterval / 2)
		notify <- struct{}{}
		synctest.Wait()
		require.Equal(t, int32(2), queues.lists.Load())
		require.Equal(t, int32(1), items.scanCalls.Load(), "the retry is not due yet")

		time.Sleep(queueProcessFallbackInterval / 2)
		synctest.Wait()
		require.Equal(t, int32(2), items.scanCalls.Load(), "the retry passes at its deadline")
	})
}

func TestQueueProcessorWaitsForWorkerChange(t *testing.T) {
	f := newQueueFixture(t).withDAG("waiting", 1).enqueueRuns(1)
	workers := store.NewWorkerHeartbeatStore(file.NewCollection(filepath.Join(f.distributedDir, "workers")))
	dispatcher := &mockDispatcher{}
	synctest.Test(t, func(t *testing.T) {
		f.withProcessor(config.Queues{}, WithWorkerHeartbeatStore(workers))
		f.processor.dagExecutor = NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, "")
		queues := &countingQueueListStore{QueueStore: f.queueStore, names: []string{f.dag.Name}}
		f.processor.queueStore = queues
		f.processor.Start(t.Context(), nil)
		defer f.processor.Stop()
		synctest.Wait()

		time.Sleep(queueProcessFallbackInterval - time.Second)
		synctest.Wait()
		require.Equal(t, int32(1), queues.lists.Load(), "waiting for a worker should not rescan queues")
		require.Zero(t, dispatcher.callCount.Load())

		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, int32(2), queues.lists.Load(), "worker checks should not postpone the fallback")

		require.NoError(t, workers.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{WorkerID: "late"}))
		time.Sleep(queueProcessMinInterval)
		synctest.Wait()
		require.Equal(t, int32(1), dispatcher.callCount.Load(), "a new worker should unblock the run")
	})
}

// A run's end wakes a pass at once, whether the loop is idle or holding a
// wake to keep passes the minimum interval apart.
func TestQueueProcessorPassesAtOnceWhenRunEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queueStore := &countingQueueListStore{}
		processor := NewQueueProcessor(queueStore, nil, nil, nil, config.Queues{})
		processor.Start(t.Context(), nil)
		defer processor.Stop()
		synctest.Wait()
		require.Equal(t, int32(1), queueStore.lists.Load(), "the first pass runs at start")

		processor.runEnded()
		synctest.Wait()
		require.Equal(t, int32(2), queueStore.lists.Load(), "an idle loop passes at once")

		processor.wakeUp()
		synctest.Wait()
		require.Equal(t, int32(2), queueStore.lists.Load(), "another wake waits out the interval")

		processor.runEnded()
		synctest.Wait()
		require.Equal(t, int32(3), queueStore.lists.Load(), "a held wake passes at once")
	})
}

// A lease release wakes a pass sooner than another wake does, yet a burst
// of releases shares one pass a fixed interval after the last.
func TestQueueProcessorSpacesLeaseReleasePasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queueStore := &countingQueueListStore{}
		processor := NewQueueProcessor(queueStore, nil, nil, nil, config.Queues{})
		processor.Start(t.Context(), nil)
		defer processor.Stop()
		synctest.Wait()
		require.Equal(t, int32(1), queueStore.lists.Load(), "the first pass runs at start")

		processor.leaseReleased()
		synctest.Wait()
		require.Equal(t, int32(1), queueStore.lists.Load(), "a release just after a pass waits")
		time.Sleep(leaseReleaseMinInterval)
		synctest.Wait()
		require.Equal(t, int32(2), queueStore.lists.Load(), "the release passes after its interval")

		processor.wakeUp()
		synctest.Wait()
		processor.leaseReleased()
		processor.leaseReleased()
		time.Sleep(leaseReleaseMinInterval)
		synctest.Wait()
		require.Equal(t, int32(3), queueStore.lists.Load(), "releases shorten a held wake and share its pass")
	})
}

// The end of a run the processor launched wakes a pass at once.
func TestQueueProcessorWakesAtOnceOnLaunchedRunEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("launches a shell script as the executable")
	}
	executable := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 1\n"), 0o700))
	f := newQueueFixture(t).
		withDAG("run-end-dag", 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false).
		withExecutable(executable)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeManual)

	f.processor.ProcessQueueItems(f.ctx, "run-end-dag")
	select {
	case <-f.processor.runEndCh:
	case <-time.After(10 * time.Second):
		t.Fatal("the run's end woke no pass at once")
	}
}

// countingQueueListStore counts the passes that list queues.
type countingQueueListStore struct {
	queuedomain.QueueStore
	names []string
	lists atomic.Int32
}

func (s *countingQueueListStore) QueueList(context.Context) ([]string, error) {
	s.lists.Add(1)
	return s.names, nil
}

func TestWorkerEligibilityGenerationTracksRoutingChanges(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	record := dispatch.WorkerHeartbeatRecord{
		WorkerID:        "worker-1",
		Labels:          map[string]string{"region": "east", "type": "gpu"},
		Stats:           &dispatch.WorkerStats{BusyPollers: 1},
		LastHeartbeatAt: now.UnixMilli(),
	}
	base := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{record}, observedAt: now}).generation(true, time.Minute)

	updatedHeartbeat := record
	updatedHeartbeat.LastHeartbeatAt = now.Add(time.Second).UnixMilli()
	updatedHeartbeat.Stats = &dispatch.WorkerStats{BusyPollers: 2}
	stable := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{updatedHeartbeat}, observedAt: now}).generation(true, time.Minute)
	assert.Equal(t, base, stable, "heartbeat timestamps and worker stats do not affect routing")

	changedLabels := record
	changedLabels.Labels = map[string]string{"region": "west", "type": "gpu"}
	labelsGeneration := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{changedLabels}, observedAt: now}).generation(true, time.Minute)
	assert.NotEqual(t, base, labelsGeneration)

	upgraded := record
	upgraded.ConnectionConsumers = []string{"hold"}
	upgradedGeneration := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{upgraded}, observedAt: now}).generation(true, time.Minute)
	assert.NotEqual(t, base, upgradedGeneration)

	everyNamespace := record
	everyNamespace.Namespaces = true
	namespacesGeneration := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{everyNamespace}, observedAt: now}).generation(true, time.Minute)
	assert.NotEqual(t, base, namespacesGeneration)

	joinedGeneration := (&workerHeartbeatSnapshot{
		records:    []dispatch.WorkerHeartbeatRecord{record, {WorkerID: "worker-2", LastHeartbeatAt: now.UnixMilli()}},
		observedAt: now,
	}).generation(true, time.Minute)
	assert.NotEqual(t, base, joinedGeneration)

	staleGeneration := (&workerHeartbeatSnapshot{records: []dispatch.WorkerHeartbeatRecord{record}, observedAt: now.Add(2 * time.Minute)}).generation(true, time.Minute)
	assert.NotEqual(t, base, staleGeneration)
}

func TestQueueScanGenerationRestartsOnlyChangedQueue(t *testing.T) {
	t.Parallel()

	now := time.Now()
	first := &queue{}
	second := &queue{}
	base := queueScanGeneration{queueRevision: 1}
	first.deferScan(base, now.Add(queueProcessFallbackInterval))
	second.parkScan(base)

	_, firstParked := first.scanPosition(queueScanGeneration{queueRevision: 2}, now)
	_, secondParked := second.scanPosition(base, now)
	assert.False(t, firstParked)
	assert.True(t, secondParked)
}

func TestQueueScanDefersUnchangedGenerationUntilRetryDeadline(t *testing.T) {
	t.Parallel()

	now := time.Now()
	generation := queueScanGeneration{queueRevision: 1}
	q := &queue{}
	q.deferScan(generation, now.Add(queueProcessFallbackInterval))

	_, parked := q.scanPosition(generation, now.Add(queueProcessFallbackInterval-time.Second))
	assert.True(t, parked)

	_, parked = q.scanPosition(generation, now.Add(queueProcessFallbackInterval))
	assert.False(t, parked)
}

func TestQueueScanRetainsRetryAcrossPages(t *testing.T) {
	t.Parallel()

	now := time.Now()
	generation := queueScanGeneration{queueRevision: 1}
	q := &queue{}
	q.advanceScan(generation, "next-page", true)
	q.finishScan(generation, false, now.Add(queueProcessFallbackInterval))

	_, parked := q.scanPosition(generation, now.Add(queueProcessFallbackInterval-time.Second))
	assert.True(t, parked)

	_, parked = q.scanPosition(generation, now.Add(queueProcessFallbackInterval))
	assert.False(t, parked)
}

func TestQueueProcessorRetriesUnreadableItemAfterFallback(t *testing.T) {
	dagName := "unreadable-item-dag"
	f := newQueueFixture(t).
		withDAG(dagName, 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false).
		withExecutable(unlaunchableExecutable(t))
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeManual)

	queueStore := &unreadableQueueScanStore{QueueStore: f.queueStore}
	queueStore.unreadable.Store(true)
	f.processor.queueStore = queueStore

	f.processor.ProcessQueueItems(f.ctx, dagName)
	assert.Equal(t, int32(1), queueStore.scanCalls.Load())

	f.processor.ProcessQueueItems(f.ctx, dagName)
	assert.Equal(t, int32(1), queueStore.scanCalls.Load(), "unreadable item should not be retried before the fallback deadline")

	queueStore.unreadable.Store(false)
	reachRetryScan(t, f.getQueue(dagName))

	f.processor.ProcessQueueItems(f.ctx, dagName)
	assert.Equal(t, int32(2), queueStore.scanCalls.Load())
	items, err := f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	assert.Empty(t, items)
}

// A local run skipped while the executable is missing is selected again on
// the fallback scan once the executable exists.
func TestQueueProcessorRetriesRunHeldByMissingExecutable(t *testing.T) {
	dagName := "missing-executable-dag"
	executable := filepath.Join(t.TempDir(), "dagu")
	f := newQueueFixture(t).
		withDAG(dagName, 1).
		withProcessor(config.Queues{}).
		simulateQueue(1, false).
		withExecutable(executable)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeManual)

	f.processor.ProcessQueueItems(f.ctx, dagName)
	items, err := f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	require.Len(t, items, 1)

	// The executable exists again but cannot be executed, so the retried
	// launch fails the run.
	require.NoError(t, os.Mkdir(executable, 0o750))
	reachRetryScan(t, f.getQueue(dagName))

	f.processor.ProcessQueueItems(f.ctx, dagName)
	items, err = f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	assert.Empty(t, items)
	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(dagName, "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Failed, status.Status)
}

type invalidatingCursorQueueStore struct {
	queuedomain.QueueStore
	calls int
}

type unreadableQueueScanStore struct {
	queuedomain.QueueStore
	unreadable atomic.Bool
	scanCalls  atomic.Int32
}

func (s *unreadableQueueScanStore) ListCursor(
	ctx context.Context,
	queueName string,
	cursor string,
	limit int,
) (pagination.CursorResult[queuedomain.QueuedItemData], error) {
	page, err := s.QueueStore.ListCursor(ctx, queueName, cursor, limit)
	s.scanCalls.Add(1)
	if err != nil || !s.unreadable.Load() {
		return page, err
	}
	for i, item := range page.Items {
		page.Items[i] = unreadableQueuedItem{QueuedItemData: item}
	}
	return page, nil
}

type unreadableQueuedItem struct {
	queuedomain.QueuedItemData
}

func (unreadableQueuedItem) Data() (*ir.DAGRunRef, error) {
	return nil, errors.New("queue item temporarily unreadable")
}

func (s *invalidatingCursorQueueStore) ListCursor(
	context.Context,
	string,
	string,
	int,
) (pagination.CursorResult[queuedomain.QueuedItemData], error) {
	s.calls++
	switch s.calls {
	case 1:
		return pagination.CursorResult[queuedomain.QueuedItemData]{
			Items:      []queuedomain.QueuedItemData{testQueuedItem{id: "old-head"}},
			HasMore:    true,
			NextCursor: "stale-cursor",
		}, nil
	case 2:
		return pagination.CursorResult[queuedomain.QueuedItemData]{}, pagination.ErrInvalidCursor
	default:
		return pagination.CursorResult[queuedomain.QueuedItemData]{
			Items: []queuedomain.QueuedItemData{testQueuedItem{id: "new-head"}},
		}, nil
	}
}

type blockingQueueScanStore struct {
	queuedomain.QueueStore
	queueNames []string
	entered    chan string
	release    chan struct{}
}

type pagedQueueScanStore struct {
	queuedomain.QueueStore
	revision  atomic.Int64
	scanCalls atomic.Int32
	itemCount int
	// itemErr, when set, is the error each item's data reads with.
	itemErr error
}

func (s *pagedQueueScanStore) Revision(context.Context, string) (int64, error) {
	return s.revision.Load(), nil
}

func (s *pagedQueueScanStore) ListCursor(
	_ context.Context,
	_ string,
	cursor string,
	limit int,
) (pagination.CursorResult[queuedomain.QueuedItemData], error) {
	s.scanCalls.Add(1)
	start := 0
	if cursor != "" {
		var err error
		start, err = strconv.Atoi(cursor)
		if err != nil || start < 0 || start > s.itemCount {
			return pagination.CursorResult[queuedomain.QueuedItemData]{}, pagination.ErrInvalidCursor
		}
	}
	end := min(start+limit, s.itemCount)
	items := make([]queuedomain.QueuedItemData, 0, end-start)
	for i := start; i < end; i++ {
		id := fmt.Sprintf("item-%03d", i)
		items = append(items, testQueuedItem{id: id, ref: &ir.DAGRunRef{Name: "dag", ID: id}, err: s.itemErr})
	}
	hasMore := end < s.itemCount
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.Itoa(end)
	}
	return pagination.CursorResult[queuedomain.QueuedItemData]{
		Items:      items,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

type queueScanProcRepository struct {
	mu    sync.Mutex
	alive int
	err   error
}

func (s *queueScanProcRepository) CountAlive(context.Context, string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive, s.err
}

// IsRunAlive fails, so a dispatch stops before it reads the run repository,
// which the processors of these scan tests do not have.
func (s *queueScanProcRepository) IsRunAlive(context.Context, string, ir.DAGRunRef) (bool, error) {
	return false, errors.New("run liveness is outside these scan tests")
}

func (s *queueScanProcRepository) setAlive(alive int) {
	s.setState(alive, nil)
}

func (s *queueScanProcRepository) setState(alive int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alive = alive
	s.err = err
}

func (s *blockingQueueScanStore) QueueList(context.Context) ([]string, error) {
	return append([]string(nil), s.queueNames...), nil
}

func (s *blockingQueueScanStore) Revision(context.Context, string) (int64, error) {
	return 1, nil
}

func (s *blockingQueueScanStore) ListCursor(
	ctx context.Context,
	queueName string,
	_ string,
	_ int,
) (pagination.CursorResult[queuedomain.QueuedItemData], error) {
	select {
	case s.entered <- queueName:
	case <-ctx.Done():
		return pagination.CursorResult[queuedomain.QueuedItemData]{}, ctx.Err()
	}
	select {
	case <-s.release:
		return pagination.CursorResult[queuedomain.QueuedItemData]{}, nil
	case <-ctx.Done():
		return pagination.CursorResult[queuedomain.QueuedItemData]{}, ctx.Err()
	}
}

func TestQueueProcessor_SuspendedSchedulerManagedQueuedRunsAreAbortedAndDequeued(t *testing.T) {
	t.Parallel()

	triggers := []ir.TriggerType{
		ir.TriggerTypeScheduler,
		ir.TriggerTypeCatchUp,
		ir.TriggerTypeRetry,
	}

	for _, trigger := range triggers {
		t.Run(trigger.String(), func(t *testing.T) {
			dagName := "suspended-" + trigger.String() + "-dag"
			f := newQueueFixture(t).
				withDAG(dagName, 1).
				withProcessor(config.Queues{}, WithIsSuspended(func(_ context.Context, name string) (bool, error) {
					return name == dagName, nil
				})).
				simulateQueue(1, false)

			f.enqueueRunWithTrigger("run-1", trigger)

			f.processor.ProcessQueueItems(f.ctx, dagName)

			items, err := f.queueStore.List(f.ctx, dagName)
			require.NoError(t, err)
			require.Len(t, items, 0)

			attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(dagName, "run-1"))
			require.NoError(t, err)
			status, err := attempt.ReadStatus(f.ctx)
			require.NoError(t, err)
			assert.Equal(t, ir.Aborted, status.Status)
			assert.Equal(t, suspendedQueueDropReason, status.Error)
			assert.NotEmpty(t, status.FinishedAt)
			assert.Equal(t, trigger, status.TriggerType)
		})
	}
}

// A queued run of a DAG disabled since it was queued is aborted and leaves its
// queue, whatever queued it.
func TestQueueProcessor_DisabledDAGQueuedRunsAreAborted(t *testing.T) {
	t.Parallel()

	for _, trigger := range []ir.TriggerType{ir.TriggerTypeManual, ir.TriggerTypeScheduler, ir.TriggerTypeBackfill} {
		t.Run(trigger.String(), func(t *testing.T) {
			dagName := "disabled-" + trigger.String() + "-dag"
			f := newQueueFixture(t).
				withDAG(dagName, 1).
				withProcessor(config.Queues{}, WithIsDisabled(func(_ context.Context, snapshot *ir.DAG) bool {
					return snapshot.Name == dagName
				})).
				simulateQueue(1, false)

			f.enqueueRunWithTrigger("run-1", trigger, func(st *ir.DAGRunStatus) {
				if trigger == ir.TriggerTypeBackfill {
					st.BackfillID = "bf123456"
				}
			})
			f.processor.ProcessQueueItems(f.ctx, dagName)

			items, err := f.queueStore.List(f.ctx, dagName)
			require.NoError(t, err)
			require.Empty(t, items)
			attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(dagName, "run-1"))
			require.NoError(t, err)
			status, err := attempt.ReadStatus(f.ctx)
			require.NoError(t, err)
			assert.Equal(t, ir.Aborted, status.Status)
			assert.Equal(t, disabledQueueDropReason, status.Error)
		})
	}
}

// A run that waits for a person started before its DAG was disabled, so the
// resume an approval queues for it still starts.
func TestQueueProcessor_DisabledDAGResumeStarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("launches a shell script as the executable")
	}
	dir := t.TempDir()
	launched := filepath.Join(dir, "launched")
	executable := filepath.Join(dir, "dagu")
	require.NoError(t, os.WriteFile(executable, fmt.Appendf(nil, "#!/bin/sh\ntouch %q\nexit 1\n", launched), 0o700))
	dagName := "disabled-resume-dag"
	f := newQueueFixture(t).
		withDAG(dagName, 1).
		withProcessor(config.Queues{}, WithIsDisabled(func(context.Context, *ir.DAG) bool {
			return true
		})).
		simulateQueue(1, false).
		withExecutable(executable)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeRetry, func(st *ir.DAGRunStatus) {
		st.Resume = true
	})

	f.processor.ProcessQueueItems(f.ctx, dagName)
	select {
	case <-f.processor.runEndCh:
	case <-time.After(10 * time.Second):
		t.Fatal("the resume of a waiting run of a disabled DAG did not start")
	}
	assert.FileExists(t, launched)
}

func TestQueueProcessor_SuspendedCleanupPreservesNewRetry(t *testing.T) {
	dagName := "suspended-retry-race-dag"
	f := newQueueFixture(t).withDAG(dagName, 1)
	runRef := ir.NewDAGRunRef(dagName, "run-1")
	var enqueueErr error
	f.withProcessor(config.Queues{}, WithIsSuspended(func(ctx context.Context, name string) (bool, error) {
		attempt, err := f.dagRunRepository.FindAttempt(ctx, runRef)
		if err != nil {
			return false, err
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			return false, err
		}
		status.Status = ir.Failed
		status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		if err := attempt.Open(ctx); err != nil {
			return false, err
		}
		if err := attempt.Write(ctx, *status); err != nil {
			_ = attempt.Close(ctx)
			return false, err
		}
		if err := attempt.Close(ctx); err != nil {
			return false, err
		}
		_, enqueueErr = queuedomain.EnqueueRetry(
			ctx,
			f.dagRunRepository,
			f.queueStore,
			f.dag,
			status,
			queuedomain.EnqueueRetryOptions{Processes: f.procRepository.(queuedomain.RunProcesses)},
		)
		return name == dagName, nil
	})).simulateQueue(1, false)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeScheduler)

	items, err := f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	originalItemID := items[0].ID()

	f.processor.ProcessQueueItems(f.ctx, dagName)

	require.NoError(t, enqueueErr)
	status, err := f.dagRunRepository.FindAttempt(f.ctx, runRef)
	require.NoError(t, err)
	latest, err := status.ReadStatus(f.ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, latest.Status)
	items, err = f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NotEqual(t, originalItemID, items[0].ID())
}

func TestQueueProcessor_LeavesSchedulerManagedRunQueuedWhenSuspensionReadFails(t *testing.T) {
	dagName := "suspension-read-error-dag"
	var suspensionReads atomic.Int32
	f := newQueueFixture(t).
		withDAG(dagName, 1).
		withProcessor(config.Queues{}, WithIsSuspended(func(context.Context, string) (bool, error) {
			suspensionReads.Add(1)
			return false, errors.New("read suspend flag")
		})).
		simulateQueue(1, false)

	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeScheduler)
	f.processor.ProcessQueueItems(f.ctx, dagName)
	f.processor.ProcessQueueItems(f.ctx, dagName)
	assert.Equal(t, int32(1), suspensionReads.Load())

	items, err := f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	require.Len(t, items, 1)

	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(dagName, "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, status.Status)
}

// A queued retry of a backfill run is an operator's request: a suspended DAG
// still dispatches it, and a paused scheduler holds it queued, neither
// starting nor aborting it.
func TestQueueDispatcher_BackfillRetryOutlastsSuspensionAndWaitsOutPause(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		paused     bool
		dispatched bool
	}{
		{name: "suspended", dispatched: true},
		{name: "paused", paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dagName := "backfill-" + tc.name + "-dag"
			f := newQueueFixture(t).withDAG(dagName, 1)
			run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			require.NoError(t, run.Open(f.ctx))
			st := ir.InitialStatus(f.dag)
			st.Status, st.DAGRunID, st.AttemptID = ir.Queued, "run-1", run.ID()
			st.TriggerType, st.BackfillID = ir.TriggerTypeRetry, "bf123456"
			require.NoError(t, run.Write(f.ctx, st))
			require.NoError(t, run.Close(f.ctx))
			runRef := ir.NewDAGRunRef(dagName, "run-1")
			require.NoError(t, f.queueStore.Enqueue(f.ctx, dagName, queuedomain.QueuePriorityLow, runRef))
			items, err := f.queueStore.List(f.ctx, dagName)
			require.NoError(t, err)
			require.Len(t, items, 1)

			procRepository := &mockProcRepository{}
			procRepository.On("IsRunAlive", mock.Anything, dagName, runRef).Return(false, nil).Once()
			if tc.dispatched {
				procRepository.On("IsRunAlive", mock.Anything, dagName, runRef).Return(true, nil).Once()
			}
			dispatcher := &mockDispatcher{}
			queueDispatcher := newQueueDispatcher(queueDispatchDeps{
				queueStore:       f.queueStore,
				dagRunRepository: f.dagRunRepository,
				procRepository:   procRepository,
				dagExecutor:      NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, ""),
				isSuspended:      func(context.Context, string) (bool, error) { return true, nil },
				isPaused:         func(context.Context) (bool, error) { return tc.paused, nil },
				backoffConfig: BackoffConfig{
					InitialInterval:    10 * time.Millisecond,
					MaxInterval:        50 * time.Millisecond,
					MaxRetries:         2,
					StartupGracePeriod: time.Second,
				},
			})

			dispatched := queueDispatcher.dispatchQueuedItem(f.ctx, items[0], dagName, queueDispatchBatch{maxConcurrency: 1}, &queue{}, nil)

			assert.Equal(t, tc.dispatched, dispatched)
			assert.Equal(t, int32(map[bool]int{true: 1}[tc.dispatched]), dispatcher.callCount.Load())
			attempt, err := f.dagRunRepository.FindAttempt(f.ctx, runRef)
			require.NoError(t, err)
			status, err := attempt.ReadStatus(f.ctx)
			require.NoError(t, err)
			assert.Equal(t, ir.Queued, status.Status, "the run is not aborted")
			procRepository.AssertExpectations(t)
		})
	}
}

func TestQueueProcessor_SuspendedManualQueuedRunStillDispatches(t *testing.T) {
	dagName := "suspended-manual-dag"
	f := newQueueFixture(t).withDAG(dagName, 1)
	f.enqueueRunWithTrigger("run-1", ir.TriggerTypeManual)

	items, err := f.queueStore.List(f.ctx, dagName)
	require.NoError(t, err)
	require.Len(t, items, 1)

	runRef := ir.NewDAGRunRef(dagName, "run-1")
	procRepository := &mockProcRepository{}
	procRepository.On("IsRunAlive", mock.Anything, dagName, runRef).Return(false, nil).Once()
	procRepository.On("IsRunAlive", mock.Anything, dagName, runRef).Return(true, nil).Once()
	dispatcher := &mockDispatcher{}

	queueDispatcher := newQueueDispatcher(queueDispatchDeps{
		queueStore:       f.queueStore,
		dagRunRepository: f.dagRunRepository,
		procRepository:   procRepository,
		dagExecutor:      NewDAGExecutor(dispatcher, nil, config.ExecutionModeDistributed, ""),
		isSuspended:      func(_ context.Context, name string) (bool, error) { return name == dagName, nil },
		backoffConfig: BackoffConfig{
			InitialInterval:    10 * time.Millisecond,
			MaxInterval:        50 * time.Millisecond,
			MaxRetries:         2,
			StartupGracePeriod: time.Second,
		},
	})

	dispatched := queueDispatcher.dispatchQueuedItem(f.ctx, items[0], dagName, queueDispatchBatch{
		maxConcurrency:        1,
		nonAdmissionOccupancy: 0,
	}, &queue{}, nil)
	require.True(t, dispatched)
	assert.Equal(t, int32(1), dispatcher.callCount.Load())

	attempt, err := f.dagRunRepository.FindAttempt(f.ctx, runRef)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, status.Status)

	procRepository.AssertExpectations(t)
}

type mockDispatchTaskStore struct {
	countOutstandingByQueueFunc func(context.Context, string, time.Duration) (int, error)
	hasOutstandingAttemptFunc   func(context.Context, string, time.Duration) (bool, error)
}

func (m *mockDispatchTaskStore) Enqueue(context.Context, *dispatch.DispatchTask) error {
	return nil
}

func (m *mockDispatchTaskStore) ClaimNext(context.Context, dispatch.DispatchTaskClaim) (*dispatch.ClaimedDispatchTask, error) {
	return nil, nil
}

func (m *mockDispatchTaskStore) GetClaim(context.Context, string) (*dispatch.ClaimedDispatchTask, error) {
	return nil, dispatch.ErrDispatchTaskNotFound
}

func (m *mockDispatchTaskStore) ReleaseClaim(context.Context, string) error {
	return nil
}

func (m *mockDispatchTaskStore) DeleteClaim(context.Context, string) error {
	return nil
}

func (m *mockDispatchTaskStore) MarkClaimLeasing(context.Context, string) error {
	return nil
}

func (m *mockDispatchTaskStore) ListBundleDigests(context.Context) ([]string, error) {
	return nil, nil
}

func (m *mockDispatchTaskStore) CountOutstandingByQueue(ctx context.Context, _ dispatch.NamespaceScope, queueName string, claimTimeout time.Duration) (int, error) {
	if m.countOutstandingByQueueFunc != nil {
		return m.countOutstandingByQueueFunc(ctx, queueName, claimTimeout)
	}
	return 0, nil
}

func (m *mockDispatchTaskStore) HasOutstandingAttempt(ctx context.Context, attemptKey string, claimTimeout time.Duration) (bool, error) {
	if m.hasOutstandingAttemptFunc != nil {
		return m.hasOutstandingAttemptFunc(ctx, attemptKey, claimTimeout)
	}
	return false, nil
}

func (m *mockDispatchTaskStore) HasOutstandingAttemptUncached(ctx context.Context, attemptKey string) (bool, error) {
	return m.HasOutstandingAttempt(ctx, attemptKey, 0)
}

func (*mockDispatchTaskStore) NamespaceTask(context.Context, string) (*dispatch.DispatchTask, error) {
	return nil, nil
}

func (*mockDispatchTaskStore) NotifyLeaseRelease() {}

func (m *mockDispatchTaskStore) ListExpiredHeld(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (m *mockDispatchTaskStore) ListStalePending(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (m *mockDispatchTaskStore) ListBoundPending(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (m *mockDispatchTaskStore) ExpirePending(context.Context, string, string, time.Time, time.Time) (bool, error) {
	return false, nil
}

func (m *mockDispatchTaskStore) DeletePending(context.Context, string) error {
	return nil
}

func TestQueueProcessor_CheckStartupStatusTreatsRunningStatusAsStarted(t *testing.T) {
	f := newQueueFixture(t).withDAG("startup-running-dag", 1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold))

	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), "running-startup-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, run.Open(f.ctx))
	status := ir.InitialStatus(f.dag)
	status.Status = ir.Running
	status.DAGRunID = "running-startup-run"
	status.AttemptID = run.ID()
	require.NoError(t, run.Write(f.ctx, status))
	require.NoError(t, run.Close(f.ctx))

	started, err := f.processor.newQueueDispatcher().checkStartupStatus(
		f.ctx,
		f.dag.Name,
		ir.NewDAGRunRef(f.dag.Name, "running-startup-run"),
		startupWaitState{launchedAt: time.Now().Add(-time.Second)},
	)
	require.NoError(t, err)
	assert.True(t, started)
}

func TestQueueProcessor_CheckStartupStatusTreatsFreshDistributedLeaseAsStarted(t *testing.T) {
	f := newQueueFixture(t).withDAG("startup-lease-dag", 1).
		withProcessor(config.Queues{}, WithLeaseStaleThreshold(freshDistributedTestThreshold))

	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), "lease-startup-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, run.Open(f.ctx))
	status := ir.InitialStatus(f.dag)
	status.Status = ir.Queued
	status.DAGRunID = "lease-startup-run"
	status.AttemptID = run.ID()
	status.AttemptKey = ir.GenerateAttemptKey(f.dag.Name, "lease-startup-run", f.dag.Name, "lease-startup-run", run.ID())
	require.NoError(t, run.Write(f.ctx, status))
	require.NoError(t, run.Close(f.ctx))

	require.NoError(t, f.leaseStore.Upsert(f.ctx, dispatch.DAGRunLease{
		AttemptKey:      status.AttemptKey,
		DAGRun:          ir.NewDAGRunRef(f.dag.Name, "lease-startup-run"),
		Root:            ir.NewDAGRunRef(f.dag.Name, "lease-startup-run"),
		AttemptID:       run.ID(),
		QueueName:       f.dag.Name,
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	started, err := f.processor.newQueueDispatcher().checkStartupStatus(
		f.ctx,
		f.dag.Name,
		ir.NewDAGRunRef(f.dag.Name, "lease-startup-run"),
		startupWaitState{launchedAt: time.Now().Add(-time.Second)},
	)
	require.NoError(t, err)
	assert.True(t, started)
}

func TestQueueProcessor_GlobalQueueIgnoresDAGMaxActiveRuns(t *testing.T) {
	// Global queue config: MaxActiveRuns=5
	// DAG config: maxActiveRuns=1
	// Expected: Global queue should use 5, NOT be overwritten by DAG's 1
	f := newQueueFixture(t).withDAG("dag-with-low-concurrency", 1).withProcessor(config.Queues{
		Enabled: true, Config: []config.QueueConfig{{Name: "global-queue", MaxActiveRuns: 5}},
	})

	// Enqueue 5 items to the global queue
	for i := 1; i <= 5; i++ {
		f.enqueueToQueue("global-queue", fmt.Sprintf("run-%d", i), queuedomain.QueuePriorityHigh)
	}

	// Verify initial maxConcurrency is 5 (from global config)
	require.Equal(t, 5, f.getQueue("global-queue").getMaxConcurrency(), "Global queue should have maxConcurrency=5 from config")

	// Process items
	f.processor.ProcessQueueItems(f.ctx, "global-queue")

	// Verify maxConcurrency is STILL 5 (not overwritten by DAG's maxActiveRuns=1)
	assert.Equal(t, 5, f.getQueue("global-queue").getMaxConcurrency(), "Global queue maxConcurrency should NOT be overwritten by DAG")

	// Verify all 5 items were processed in the batch (not just 1)
	assert.Contains(t, f.logs(), "count=5", "Should process 5 items, not 1")
}

func TestQueueProcessor_GlobalQueueViaLoop(t *testing.T) {
	// This test mimics the real scheduler flow where ProcessQueueItems
	// is called via the loop, not directly.
	f := newQueueFixture(t).withDAG("loop-dag", 1).withProcessor(config.Queues{
		Enabled: true, Config: []config.QueueConfig{{Name: "global-queue", MaxActiveRuns: 3}},
	})

	// Enqueue 3 items BEFORE calling process (mimics real scenario)
	for i := 1; i <= 3; i++ {
		f.enqueueToQueue("global-queue", fmt.Sprintf("run-%d", i), queuedomain.QueuePriorityHigh)
	}

	// Verify queue list returns the global queue
	queueList, err := f.queueStore.QueueList(f.ctx)
	require.NoError(t, err)
	require.Contains(t, queueList, "global-queue")

	// Simulate what loop() does: check if queue exists in p.queues
	q := f.getQueue("global-queue")
	require.Equal(t, 3, q.getMaxConcurrency(), "Global queue should have maxConcurrency=3")
	require.True(t, q.isGlobalQueue(), "Should be marked as global queue")

	// Process
	f.processor.ProcessQueueItems(f.ctx, "global-queue")

	// Verify all 3 items processed
	t.Logf("Logs: %s", f.logs())
	assert.Contains(t, f.logs(), "count=3", "Should process all 3 items")
	assert.Contains(t, f.logs(), "max-concurrency=3", "maxConcurrency should be 3")
}
