// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

const (
	repeatDefinition = "steps:\n  - name: wait\n    run: sleep 1\n"
	repeatAttemptID  = "a1b2c3d4e5f6"
)

// lossyDispatchServer admits each dispatch on the coordinator and drops the
// first reply, as a timeout or a reset connection does after admission.
type lossyDispatchServer struct {
	*Handler
	calls    atomic.Int32
	admitted func()
}

func (s *lossyDispatchServer) Dispatch(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	resp, err := s.Handler.Dispatch(ctx, req)
	if s.calls.Add(1) == 1 && err == nil {
		s.admitted()
		return nil, status.Error(codes.Unavailable, "connection reset by peer")
	}
	return resp, err
}

func startCoordinatorServer(t *testing.T, service coordinatorv1.CoordinatorServiceServer) string {
	t.Helper()
	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, service)
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, healthServer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

// claimAll claims every queued task and returns how many there were. It
// reads the shared records through a new store, so it also counts tasks
// that another coordinator's store queued.
func (f *holdFixture) claimAll(t *testing.T) int {
	t.Helper()
	tasks := newTestDispatchTaskStore(f.baseDir)
	for n := 0; ; n++ {
		claimed, err := tasks.ClaimNext(t.Context(), dispatch.DispatchTaskClaim{
			WorkerID:     "worker-gpu",
			PollerID:     fmt.Sprintf("poller-%d", n),
			Labels:       map[string]string{"type": "gpu"},
			ClaimTimeout: time.Minute,
		})
		require.NoError(t, err)
		if claimed == nil {
			return n
		}
	}
}

func (f *holdFixture) attempt(runID string) *mockAttempt {
	f.runs.mu.Lock()
	defer f.runs.mu.Unlock()
	return f.runs.attempts[runID]
}

func (f *holdFixture) subAttempt(rootID, runID string) *mockAttempt {
	f.runs.mu.Lock()
	defer f.runs.mu.Unlock()
	return f.runs.subAttempts[rootID+":"+runID]
}

func repeatTask(runID string) *coordinatorv1.Task {
	return &coordinatorv1.Task{
		Operation:  coordinatorv1.Operation_OPERATION_START,
		DagRunId:   runID,
		Target:     "routed",
		Definition: repeatDefinition,
		AttemptId:  repeatAttemptID,
	}
}

// A reply lost after the coordinator admitted the run makes the client retry;
// the retry reports success for the same attempt instead of admitting the
// run a second time.
func TestDispatchLostReplyAdmitsOnce(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	var admitted *mockAttempt
	server := &lossyDispatchServer{Handler: f.h}
	server.admitted = func() { admitted = f.attempt("run-lost") }
	registry, err := NewStaticRegistry([]string{startCoordinatorServer(t, server)})
	require.NoError(t, err)
	config := DefaultConfig()
	config.MaxRetries = 2
	config.RetryInterval = time.Millisecond
	client := New(registry, config)
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })

	err = client.Dispatch(t.Context(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
		Operation:  dispatch.DispatchOperationStart,
		DAGRunID:   "run-lost",
		Target:     "routed",
		Definition: repeatDefinition,
	}})
	require.NoError(t, err)

	assert.EqualValues(t, 2, server.calls.Load())
	require.NotNil(t, admitted)
	assert.Same(t, admitted, f.attempt("run-lost"), "the retry must not create another attempt")
	assert.Equal(t, 1, f.claimAll(t))
}

// Each caller sends its own task shape; a repeat of any of them succeeds for
// the attempt the first call admitted.
func TestDispatchRepeatIsIdempotent(t *testing.T) {
	t.Parallel()

	retried := &ir.DAGRunStatus{Name: "routed", DAGRunID: "run-retry", AttemptID: "prev01", Status: ir.Failed}
	previous, err := convert.DAGRunStatusToProto(retried)
	require.NoError(t, err)

	tests := []struct {
		name    string
		setup   func(*holdFixture)
		task    func() *coordinatorv1.Task
		attempt func(*holdFixture) *mockAttempt
	}{
		{
			// The CLI and the API start a run.
			name:    "Start",
			task:    func() *coordinatorv1.Task { return repeatTask("run-start") },
			attempt: func(f *holdFixture) *mockAttempt { return f.attempt("run-start") },
		},
		{
			// The API retries a finished run.
			name:  "Retry",
			setup: func(f *holdFixture) { f.runs.addAttempt(ir.NewDAGRunRef("routed", "run-retry"), retried) },
			task: func() *coordinatorv1.Task {
				task := repeatTask("run-retry")
				task.Operation = coordinatorv1.Operation_OPERATION_RETRY
				task.PreviousStatus = previous
				return task
			},
			attempt: func(f *holdFixture) *mockAttempt { return f.attempt("run-retry") },
		},
		{
			// A parent run starts a sub-DAG run.
			name: "SubDAG",
			task: func() *coordinatorv1.Task {
				task := repeatTask("run-child")
				task.RootDagRunName, task.RootDagRunId = "parent", "run-root"
				task.ParentDagRunName, task.ParentDagRunId = "parent", "run-root"
				return task
			},
			attempt: func(f *holdFixture) *mockAttempt { return f.subAttempt("run-root", "run-child") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHoldFixture(t, 0)
			if tt.setup != nil {
				tt.setup(f)
			}

			_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: tt.task()})
			require.NoError(t, err)
			admitted := tt.attempt(f)
			require.NotNil(t, admitted)
			assert.Equal(t, repeatAttemptID, admitted.ID())

			_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: tt.task()})
			require.NoError(t, err)

			assert.Same(t, admitted, tt.attempt(f), "the repeat must not create another attempt")
			assert.Equal(t, 1, f.claimAll(t))
		})
	}
}

// The scheduler dispatches a queued run by its queued attempt; a repeat
// queues it no second time.
func TestDispatchRepeatOfQueuedRun(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	queued := &ir.DAGRunStatus{Name: "routed", DAGRunID: "run-queued", AttemptID: "queued01", Status: ir.Queued}
	f.runs.addAttempt(ir.NewDAGRunRef("routed", "run-queued"), queued)
	previous, err := convert.DAGRunStatusToProto(queued)
	require.NoError(t, err)
	task := func() *coordinatorv1.Task {
		task := repeatTask("run-queued")
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		task.PreviousStatus = previous
		return task
	}

	for range 2 {
		_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task()})
		require.NoError(t, err)
	}

	assert.Equal(t, 1, f.claimAll(t))
}

// A repeat whose definition differs from the attempt it names is refused.
func TestDispatchRepeatConflictIsRefused(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-conflict")})
	require.NoError(t, err)
	admitted := f.attempt("run-conflict")

	conflicting := repeatTask("run-conflict")
	conflicting.Definition = "steps:\n  - name: other\n    run: echo other\n"
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: conflicting})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "different definition")

	assert.Same(t, admitted, f.attempt("run-conflict"))
	assert.Equal(t, 1, f.claimAll(t))
}

// A coordinator that stopped after it created the attempt but before it
// queued the task leaves the admission to the repeat.
func TestDispatchRepeatFinishesInterruptedAdmission(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-cut")})
	require.NoError(t, err)
	admitted := f.attempt("run-cut")
	require.NoError(t, f.dispatches.DeletePending(t.Context(), f.status(t, "run-cut").AttemptKey))

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-cut")})
	require.NoError(t, err)

	assert.Same(t, admitted, f.attempt("run-cut"))
	assert.Equal(t, 1, f.claimAll(t))
}

// flakyEnqueueStore fails the first enqueue, as a transient write failure
// does, and then queues as the shared store does.
type flakyEnqueueStore struct {
	dispatch.DispatchTaskStore
	failed atomic.Bool
}

func (s *flakyEnqueueStore) Enqueue(ctx context.Context, task *dispatch.DispatchTask) error {
	if s.failed.CompareAndSwap(false, true) {
		return errors.New("transient write failure")
	}
	return s.DispatchTaskStore.Enqueue(ctx, task)
}

func newDispatchClient(t *testing.T, service coordinatorv1.CoordinatorServiceServer) Client {
	t.Helper()
	registry, err := NewStaticRegistry([]string{startCoordinatorServer(t, service)})
	require.NoError(t, err)
	config := DefaultConfig()
	config.MaxRetries = 2
	config.RetryInterval = time.Millisecond
	client := New(registry, config)
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	return client
}

// The client's retry of a transient enqueue failure admits the attempt the
// coordinator rolled back, instead of being refused for its ID.
func TestDispatchRetryAfterRollbackAdmits(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()
	f := newHoldFixture(t, 0)
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    &flakyEnqueueStore{DispatchTaskStore: f.dispatches},
		WorkerHeartbeatStore: f.heartbeats,
	})
	t.Cleanup(func() { h.Close(context.Background()) })
	var first *mockAttempt
	client := newDispatchClient(t, &recordingDispatchServer{Handler: h, first: func() { first = f.attempt("run-flaky") }})

	err := client.Dispatch(t.Context(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
		Operation:  dispatch.DispatchOperationStart,
		DAGRunID:   "run-flaky",
		Target:     "routed",
		Definition: repeatDefinition,
	}})
	require.NoError(t, err)

	require.NotNil(t, first)
	assert.Same(t, first, f.attempt("run-flaky"), "the retry must admit the rolled-back attempt")
	runStatus := f.status(t, "run-flaky")
	assert.Equal(t, ir.NotStarted, runStatus.Status)
	assert.Empty(t, runStatus.Error)
	assert.Equal(t, 1, f.claimAll(t))
}

// recordingDispatchServer calls first after the first dispatch returns.
type recordingDispatchServer struct {
	*Handler
	calls atomic.Int32
	first func()
}

func (s *recordingDispatchServer) Dispatch(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	resp, err := s.Handler.Dispatch(ctx, req)
	if s.calls.Add(1) == 1 {
		s.first()
	}
	return resp, err
}

// A repeat that arrives after another attempt replaced the one it names is
// refused, and no second attempt takes its ID.
func TestDispatchRepeatOfSupersededAttemptIsRefused(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()
	baseDir := t.TempDir()
	heartbeats := newTestWorkerHeartbeatStore(baseDir)
	require.NoError(t, heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-gpu", Labels: map[string]string{"type": "gpu"}, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	runs := testutil.NewFileDAGRunRepository(filepath.Join(baseDir, "dag-runs"), persis.DAGRunRepositoryOptions{})
	f := &holdFixture{baseDir: baseDir, heartbeats: heartbeats, dispatches: newTestDispatchTaskStore(baseDir)}
	f.h = NewHandler(HandlerConfig{
		DAGRunRepository:     runs,
		DispatchTaskStore:    f.dispatches,
		WorkerHeartbeatStore: heartbeats,
	})
	t.Cleanup(func() { f.h.Close(context.Background()) })
	ref := ir.NewDAGRunRef("routed", "run-late")

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask(ref.ID)})
	require.NoError(t, err)
	retry := repeatTask(ref.ID)
	retry.Operation = coordinatorv1.Operation_OPERATION_RETRY
	retry.AttemptId = "f6e5d4c3b2a1"
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: retry})
	require.NoError(t, err)

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask(ref.ID)})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "no longer the latest")

	latest, err := runs.FindAttempt(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, retry.AttemptId, latest.ID())
	assert.Equal(t, 2, f.claimAll(t))
}

// A repeat that reaches another coordinator sees the task the first one
// queued in the shared store, before either reconciles its index.
func TestDispatchRepeatAcrossCoordinators(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	other := newTestDispatchTaskStore(f.baseDir)
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    other,
		WorkerHeartbeatStore: f.heartbeats,
	})
	t.Cleanup(func() { h.Close(context.Background()) })
	// The second coordinator builds its index before the first call queues.
	_, err := other.HasOutstandingAttempt(t.Context(), "unrelated", 0)
	require.NoError(t, err)

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-ha")})
	require.NoError(t, err)
	admitted := f.attempt("run-ha")
	_, err = h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-ha")})
	require.NoError(t, err)

	assert.Same(t, admitted, f.attempt("run-ha"))
	assert.Equal(t, 1, f.claimAll(t))
}

// A repeat of an admitted dispatch succeeds after its bound worker went
// offline; a new dispatch to that worker is still refused.
func TestDispatchRepeatSurvivesOfflineBoundWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	f.heartbeat(t, "node-a", nil)
	bound := func(runID string) *coordinatorv1.Task {
		task := repeatTask(runID)
		task.TargetWorkerId, task.BoundNode = "node-a", "node-a"
		return task
	}
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: bound("run-bound")})
	require.NoError(t, err)
	admitted := f.attempt("run-bound")
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "node-a", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: bound("run-bound")})
	require.NoError(t, err)
	assert.Same(t, admitted, f.attempt("run-bound"))

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: bound("run-other")})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "offline")
}

// A repeated queue dispatch to a bound worker that went offline succeeds for
// the queued task instead of failing the run.
func TestDispatchQueuedRepeatSurvivesOfflineBoundWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	f.heartbeat(t, "node-a", nil)
	queued := &ir.DAGRunStatus{Name: "routed", DAGRunID: "run-qbound", AttemptID: "queued02", Status: ir.Queued}
	f.runs.addAttempt(ir.NewDAGRunRef("routed", "run-qbound"), queued)
	previous, err := convert.DAGRunStatusToProto(queued)
	require.NoError(t, err)
	task := func() *coordinatorv1.Task {
		task := repeatTask("run-qbound")
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		task.PreviousStatus = previous
		task.TargetWorkerId, task.BoundNode = "node-a", "node-a"
		return task
	}
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task()})
	require.NoError(t, err)
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "node-a", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))

	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task()})
	require.NoError(t, err)
	queuedTasks, err := f.dispatches.CountOutstandingByQueue(t.Context(), dispatch.ProjectScope{}, "routed", 0)
	require.NoError(t, err)
	assert.Equal(t, 1, queuedTasks)
}

// racingOutstandingStore runs during inside the shared-store lookup and then
// finds nothing, as when another coordinator drops the task meanwhile.
type racingOutstandingStore struct {
	dispatch.DispatchTaskStore
	during func()
}

func (s *racingOutstandingStore) HasOutstandingAttemptUncached(context.Context, string) (bool, error) {
	s.during()
	return false, nil
}

// A repeat that finds no task because another coordinator failed the held
// run meanwhile reports the admission and queues nothing.
func TestDispatchRepeatAfterConcurrentHoldExpiry(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	held := cpuTask("run-expired")
	held.AttemptId = repeatAttemptID
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: held})
	require.NoError(t, err)
	require.Equal(t, ir.Queued, f.status(t, "run-expired").Status)

	racing := &racingOutstandingStore{DispatchTaskStore: f.dispatches}
	racing.during = func() {
		expired := *f.status(t, "run-expired")
		expired.Status = ir.Failed
		expired.Error = "no worker matched in time"
		require.NoError(t, f.attempt("run-expired").Write(t.Context(), expired))
		require.NoError(t, f.dispatches.DeletePending(t.Context(), expired.AttemptKey))
	}
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    racing,
		WorkerHeartbeatStore: f.heartbeats,
		WorkerWaitTimeout:    holdWait,
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	repeat := cpuTask("run-expired")
	repeat.AttemptId = repeatAttemptID
	_, err = h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeat})
	require.NoError(t, err)

	assert.Equal(t, ir.Failed, f.status(t, "run-expired").Status)
	queuedTasks, err := f.dispatches.CountOutstandingByQueue(t.Context(), dispatch.ProjectScope{}, "routed", 0)
	require.NoError(t, err)
	assert.Zero(t, queuedTasks)
}

// A repeat whose lookup races a newer attempt of the run is refused rather
// than queuing the attempt it names.
func TestDispatchRepeatAfterConcurrentNewAttempt(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-raced")})
	require.NoError(t, err)
	require.NoError(t, f.dispatches.DeletePending(t.Context(), f.status(t, "run-raced").AttemptKey))

	racing := &racingOutstandingStore{DispatchTaskStore: f.dispatches}
	racing.during = func() {
		f.runs.addAttempt(ir.NewDAGRunRef("routed", "run-raced"), &ir.DAGRunStatus{
			Name: "routed", DAGRunID: "run-raced", AttemptID: "newer1", Status: ir.NotStarted,
		})
	}
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    racing,
		WorkerHeartbeatStore: f.heartbeats,
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	_, err = h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-raced")})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "no longer the latest")
	assert.Zero(t, f.claimAll(t))
}

// A repeat that a worker shortfall would refuse succeeds when the run it
// repeats moved on during the lookup, for a root run and a sub-DAG run alike.
func TestDispatchShortfallRepeatAfterConcurrentFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		task    func() *coordinatorv1.Task
		attempt func(*holdFixture) *mockAttempt
	}{
		{
			name:    "Root",
			task:    func() *coordinatorv1.Task { return repeatTask("run-short") },
			attempt: func(f *holdFixture) *mockAttempt { return f.attempt("run-short") },
		},
		{
			name: "SubDAG",
			task: func() *coordinatorv1.Task {
				task := repeatTask("run-short-child")
				task.RootDagRunName, task.RootDagRunId = "parent", "run-short-root"
				task.ParentDagRunName, task.ParentDagRunId = "parent", "run-short-root"
				return task
			},
			attempt: func(f *holdFixture) *mockAttempt { return f.subAttempt("run-short-root", "run-short-child") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHoldFixture(t, 0)
			_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: tt.task()})
			require.NoError(t, err)
			admitted := tt.attempt(f)
			require.NoError(t, f.dispatches.DeletePending(t.Context(), admitted.status.AttemptKey))
			require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
				WorkerID: "worker-gpu", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
			}))

			racing := &racingOutstandingStore{DispatchTaskStore: f.dispatches}
			racing.during = func() {
				failed := *admitted.status
				failed.Status = ir.Failed
				require.NoError(t, admitted.Write(t.Context(), failed))
			}
			h := NewHandler(HandlerConfig{
				DAGRunRepository:     f.runs.repository,
				DispatchTaskStore:    racing,
				WorkerHeartbeatStore: f.heartbeats,
			})
			t.Cleanup(func() { h.Close(context.Background()) })

			_, err = h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: tt.task()})
			require.NoError(t, err)
			assert.Same(t, admitted, tt.attempt(f))
		})
	}
}

// blockingEnqueueStore holds the first enqueue until release closes and then
// fails it, as a slow write that ends in an error does.
type blockingEnqueueStore struct {
	dispatch.DispatchTaskStore
	entered chan struct{}
	release chan struct{}
}

func (s *blockingEnqueueStore) Enqueue(context.Context, *dispatch.DispatchTask) error {
	close(s.entered)
	<-s.release
	return errors.New("slow write failed")
}

// A coordinator whose enqueue fails after a repeat on another coordinator
// admitted the attempt leaves the attempt to that admission.
func TestDispatchRollbackSparesAnotherAdmission(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	blocking := &blockingEnqueueStore{
		DispatchTaskStore: f.dispatches,
		entered:           make(chan struct{}),
		release:           make(chan struct{}),
	}
	slow := NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    blocking,
		WorkerHeartbeatStore: f.heartbeats,
	})
	t.Cleanup(func() { slow.Close(context.Background()) })

	slowErr := make(chan error, 1)
	go func() {
		_, err := slow.Dispatch(context.Background(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-slow")})
		slowErr <- err
	}()
	<-blocking.entered

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-slow")})
	require.NoError(t, err)
	close(blocking.release)
	require.Error(t, <-slowErr)

	assert.Equal(t, ir.NotStarted, f.status(t, "run-slow").Status)
	assert.Equal(t, 1, f.claimAll(t))
}

func (f *holdFixture) claimAndAck(t *testing.T) (*dispatch.ClaimedDispatchTask, *coordinatorv1.AckTaskClaimResponse) {
	t.Helper()
	claimed, err := f.dispatches.ClaimNext(t.Context(), dispatch.DispatchTaskClaim{
		WorkerID: "worker-gpu", PollerID: "poller-ack", Labels: map[string]string{"type": "gpu"}, ClaimTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	ack, err := f.h.AckTaskClaim(t.Context(), &coordinatorv1.AckTaskClaimRequest{
		ClaimToken: claimed.ClaimToken, WorkerId: "worker-gpu", AttemptKey: claimed.Task.AttemptKey,
	})
	require.NoError(t, err)
	return claimed, ack
}

// A duplicate task of an attempt that already finished is refused at ack and
// dropped, so no lease lets it stream logs over the finished attempt's.
func TestAckRefusesDuplicateOfFinishedAttempt(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-done")})
	require.NoError(t, err)
	first, ack := f.claimAndAck(t)
	require.True(t, ack.Accepted)

	finished := *f.status(t, "run-done")
	finished.Status = ir.Succeeded
	require.NoError(t, f.attempt("run-done").Write(t.Context(), finished))
	require.NoError(t, f.leases.Delete(t.Context(), first.Task.AttemptKey))
	duplicate := *first.Task
	duplicate.ClaimToken = ""
	duplicate.Owner = dispatch.CoordinatorEndpoint{}
	require.NoError(t, f.dispatches.Enqueue(t.Context(), &duplicate))

	claimed, ack := f.claimAndAck(t)
	assert.False(t, ack.Accepted)
	assert.Contains(t, ack.Error, "already finished")
	_, err = f.dispatches.GetClaim(t.Context(), claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
	_, err = f.leases.Get(t.Context(), first.Task.AttemptKey)
	assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}

// A rollback whose check for another admission fails marks the attempt
// failed, so the run does not wait forever with no task.
func TestDispatchRollbackWhenCheckFails(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()
	f := newHoldFixture(t, 0)
	h := NewHandler(HandlerConfig{
		DAGRunRepository: f.runs.repository,
		DispatchTaskStore: &failingDispatchTaskStore{
			enqueueErr:     errors.New("disk full"),
			outstandingErr: errors.New("listing failed"),
		},
		WorkerHeartbeatStore: f.heartbeats,
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	_, err := h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-check")})
	require.Error(t, err)

	runStatus := f.status(t, "run-check")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Contains(t, runStatus.Error, handoffFailedPrefix)
}

// The rollback reset of a repeat changes nothing when the attempt moved on,
// or another attempt replaced it, between the repeat's read and its swap.
func TestDispatchRepeatResetMisses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		change  func(*holdFixture)
		wantErr string
		want    ir.Status
	}{
		{
			name: "MovedOn",
			change: func(f *holdFixture) {
				running := *f.status(t, "run-reset")
				running.Status = ir.Running
				require.NoError(t, f.attempt("run-reset").Write(context.Background(), running))
			},
			want: ir.Running,
		},
		{
			name: "Superseded",
			change: func(f *holdFixture) {
				f.runs.addAttempt(ir.NewDAGRunRef("routed", "run-reset"), &ir.DAGRunStatus{
					Name: "routed", DAGRunID: "run-reset", AttemptID: "newer2", Status: ir.NotStarted,
				})
			},
			wantErr: "no longer the latest",
			want:    ir.NotStarted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registerCommandExecutorCapsForCoordinatorTest()
			f := newHoldFixture(t, 0)
			rollback := NewHandler(HandlerConfig{
				DAGRunRepository:     f.runs.repository,
				DispatchTaskStore:    &failingDispatchTaskStore{enqueueErr: errors.New("disk full")},
				WorkerHeartbeatStore: f.heartbeats,
			})
			t.Cleanup(func() { rollback.Close(context.Background()) })
			_, err := rollback.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-reset")})
			require.Error(t, err)
			require.Equal(t, ir.Failed, f.status(t, "run-reset").Status)

			var once sync.Once
			f.runs.beforeCompareAndSwap = func() { once.Do(func() { tt.change(f) }) }
			_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-reset")})
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Equal(t, codes.FailedPrecondition, status.Code(err))
				assert.Contains(t, err.Error(), tt.wantErr)
			}
			assert.Equal(t, tt.want, f.status(t, "run-reset").Status)
			assert.Zero(t, f.claimAll(t))
		})
	}
}

// A dispatch that creates a newer attempt of a run closes the handle the
// coordinator kept open for the attempt it replaced.
func TestDispatchClosesReplacedAttempt(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: repeatTask("run-replaced")})
	require.NoError(t, err)
	replaced := f.attempt("run-replaced")

	retry := repeatTask("run-replaced")
	retry.Operation = coordinatorv1.Operation_OPERATION_RETRY
	retry.AttemptId = "f6e5d4c3b2a1"
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: retry})
	require.NoError(t, err)

	require.NotSame(t, replaced, f.attempt("run-replaced"))
	replaced.mu.Lock()
	defer replaced.mu.Unlock()
	assert.True(t, replaced.closed, "the replaced attempt must be closed")
	assert.False(t, replaced.isOpen)
}

func TestRestorationDispatchRefusesBeforeAdmission(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, time.Minute)
	_, err := f.heartbeats.DeleteStale(t.Context(), time.Now().Add(time.Minute))
	require.NoError(t, err)
	task := repeatTask("restore-no-worker")
	previous := &ir.DAGRunStatus{
		Name: task.Target, DAGRunID: task.DagRunId, AttemptID: task.AttemptId,
		Status: ir.Queued, Resume: true, RestorationPending: true,
		QueuedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	task.Operation = coordinatorv1.Operation_OPERATION_RETRY
	task.PreviousStatus, err = convert.DAGRunStatusToProto(previous)
	require.NoError(t, err)
	attempt := f.runs.addAttempt(previous.DAGRun(), previous)
	attempt.SetDAG(&ir.DAG{Name: task.Target, YamlData: []byte(task.Definition)})
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Equal(t, reasonDispatchNoWorkers, RefusalReason(err))
	require.False(t, DispatchOutcomeUnknown(err))
	require.Zero(t, f.claimAll(t))
	f.heartbeat(t, "worker-gpu", map[string]string{"type": "gpu"})
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
	require.Equal(t, 1, f.claimAll(t))
}

type dispatchRefusalAfterLostReply struct {
	*Handler
	calls atomic.Int32
}

func (s *dispatchRefusalAfterLostReply) Dispatch(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	if s.calls.Add(1) == 1 {
		if _, err := s.Handler.Dispatch(ctx, req); err != nil {
			return nil, err
		}
		return nil, status.Error(codes.Unavailable, "synthetic lost reply after admission")
	}
	return nil, dispatchRefusal(errNoAvailableWorkers)
}

func TestRestorationLostReplyBeforeRefusal(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, time.Minute)
	server := &dispatchRefusalAfterLostReply{Handler: f.h}
	registry, err := NewStaticRegistry([]string{startCoordinatorServer(t, server)})
	require.NoError(t, err)
	config := DefaultConfig()
	config.MaxRetries = 1
	config.RetryInterval = time.Millisecond
	client := New(registry, config)
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	task := repeatTask("restore-lost")
	previous := &ir.DAGRunStatus{
		Name: task.Target, DAGRunID: task.DagRunId, AttemptID: task.AttemptId,
		Status: ir.Queued, Resume: true, RestorationPending: true,
		QueuedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	attempt := f.runs.addAttempt(previous.DAGRun(), previous)
	attempt.SetDAG(&ir.DAG{Name: task.Target, YamlData: []byte(task.Definition)})
	err = client.Dispatch(t.Context(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
		DAGRunID: task.DagRunId, AttemptID: task.AttemptId, Target: task.Target,
		Definition: task.Definition, Operation: dispatch.DispatchOperationRetry, PreviousStatus: previous,
	}})
	require.Error(t, err)
	require.GreaterOrEqual(t, server.calls.Load(), int32(2))
	require.Equal(t, reasonDispatchNoWorkers, RefusalReason(err))
	require.True(t, DispatchOutcomeUnknown(err))
	require.Equal(t, 1, f.claimAll(t))
}
